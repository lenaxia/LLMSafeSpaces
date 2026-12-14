// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// The contract-stream BUSY bridge's own unit family (review round 1,
// finding 2): confirmSessionBusy's contract pinned at the provider,
// where the 21 ChatPage families mock the provider away and the e2e
// pins only see the integration happy path. The pins:
//
//   CB-1  the half-lease throttle gates EVERY write-bearing leg, not
//         just the busySessions write: within the 15s window a repeat
//         confirm reaches neither the state write nor the sessions-cache
//         mirror (the O(sessions) rebuild + structural compare the
//         per-delta cadence must never pay — FC-6's discipline).
//   CB-2  D10 preservation, behaviorally: a delta-confirmed entry
//         (confirmEventId = the delta's broker id) KEEPS that ordering
//         id across a confirm — a later degraded flight whose cursor
//         supersedes it still removes the entry. The authority governs
//         between confirms; a confirm never immunizes the entry. The
//         confirm runs PAST the half-lease window (the gate-open
//         advance) so the preservation write actually lands — inside
//         the window the gate would suppress it and the pin would pass
//         vacuously (review round 1, finding 2).
//   CB-3  the REST-seeded entry (confirmEventId 0 — the overlay
//         convention) is likewise governed after a confirm — same
//         gate-open advance, so the write lands and the preservation
//         of the 0 stamp is what the removal tests.
//   CB-4  the #786 un-abort: live evidence for a running turn clears
//         the interrupted marker (and re-latches the badge).
//   CB-5  the heal: after a degraded flight removes the entry, the
//         next confirm re-latches it (the away/return leg's engine).
//   CB-6  the un-abort rides ABOVE the throttle gate (review round 1
//         of the remediation, finding 1): fresh-entry paths (the
//         REST overlay seed, a flight's busy-row latch) never
//         un-abort themselves — abort → busy-flight refresh → confirm
//         INSIDE the window must still clear the marker, or a
//         post-abort turn that ends inside the window renders
//         "Session was interrupted" on a completed turn.

import { act, render, screen } from "@testing-library/react";
import { useEffect } from "react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import {
  SessionActivityProvider,
  useConfirmSessionBusy,
  useIsSessionAborted,
  useIsSessionBusy,
} from "./SessionActivityProvider";
import type { SessionListItem } from "../api/types";

vi.mock("../env", () => ({ getEnv: () => ({ apiBaseUrl: "/api/v1" }) }));
vi.mock("../lib/wsLog", () => ({ wsLog: vi.fn() }));

const mockGetSessions = vi.fn();
const mockGetAlerts = vi.fn();
vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getSessions: (id: string) => mockGetSessions(id),
    getAlerts: (id: string) => mockGetAlerts(id),
  },
}));

const mockRequestStatusSnapshot = vi.fn();
vi.mock("../api/sessions", () => ({
  sessionsApi: {
    create: vi.fn(),
    requestStatusSnapshot: (id: string) => mockRequestStatusSnapshot(id),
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

// advanceHealthy advances fake time in bounded steps, pushing an SSE
// heartbeat comment before each one — the connection stays byte-alive
// while the lease sweep ticks underneath.
async function advanceHealthy(stream: ReturnType<typeof pushedReader>, ms: number) {
  const STEP = 2_500;
  let left = ms;
  while (left > 0) {
    stream.push(":\n\n");
    const step = Math.min(STEP, left);
    await vi.advanceTimersByTimeAsync(step);
    left -= step;
  }
}

// flush gives React's scheduler one deterministic act window.
async function flush() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(50);
  });
}

let confirmFn: ((workspaceId: string, sessionId: string) => void) | undefined;
let qc: QueryClient;

function Probe() {
  useQuery({ queryKey: ["sessions", "ws-1"], queryFn: () => mockGetSessions("ws-1") });
  const confirm = useConfirmSessionBusy();
  const busy = useIsSessionBusy("phrase-one");
  const aborted = useIsSessionAborted("phrase-one");
  // The probe's capture channel: the hook result lands in the outer
  // holder from an effect (the lint-sanctioned out-of-render write —
  // react-hooks/globals forbids reassigning outer variables during
  // render), after every commit; the tests call it from act().
  useEffect(() => {
    confirmFn = confirm;
  });
  return (
    <>
      <span data-testid="busy">{busy ? "yes" : "no"}</span>
      <span data-testid="aborted">{aborted ? "yes" : "no"}</span>
    </>
  );
}

function renderProbe() {
  qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <SessionActivityProvider>
          <Probe />
        </SessionActivityProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function confirm() {
  await act(async () => {
    confirmFn?.("ws-1", "phrase-one");
  });
}

function pushWatcherDelta(stream: ReturnType<typeof pushedReader>, id: number, status: "busy" | "idle" | "aborted") {
  stream.push(`id: ${id}\ndata: {"event_id":${id},"type":"session.status","workspace_id":"ws-1","session_id":"phrase-one","status":"${status}"}\n\n`);
}

function pushIdleFlight(stream: ReturnType<typeof pushedReader>, id: number, cursor: number) {
  stream.push(`id: ${id}\ndata: {"event_id":${id},"type":"session.status.snapshot_begin","workspace_id":"ws-1","snapshot_id":"f-cb"}\n\n`);
  stream.push(`id: ${id + 1}\ndata: {"event_id":${id + 1},"type":"session.status.snapshot","workspace_id":"ws-1","snapshot_id":"f-cb","data":{"cursor":${cursor},"sessions":[{"session_id":"phrase-one","derived_busy":false}]}}\n\n`);
  stream.push(`id: ${id + 2}\ndata: {"event_id":${id + 2},"type":"session.status.snapshot_complete","workspace_id":"ws-1","snapshot_id":"f-cb","snapshot_ok":true}\n\n`);
}

function pushBusyFlight(stream: ReturnType<typeof pushedReader>, id: number, cursor: number) {
  stream.push(`id: ${id}\ndata: {"event_id":${id},"type":"session.status.snapshot_begin","workspace_id":"ws-1","snapshot_id":"f-cb"}\n\n`);
  stream.push(`id: ${id + 1}\ndata: {"event_id":${id + 1},"type":"session.status.snapshot","workspace_id":"ws-1","snapshot_id":"f-cb","data":{"cursor":${cursor},"sessions":[{"session_id":"phrase-one","derived_busy":true}]}}\n\n`);
  stream.push(`id: ${id + 2}\ndata: {"event_id":${id + 2},"type":"session.status.snapshot_complete","workspace_id":"ws-1","snapshot_id":"f-cb","snapshot_ok":true}\n\n`);
}

describe("SessionActivityProvider — the contract-stream BUSY bridge (confirmSessionBusy)", () => {
  let fetchMock: ReturnType<typeof vi.fn>;
  let stream: ReturnType<typeof pushedReader>;

  beforeEach(() => {
    vi.clearAllMocks();
    fetchMock = vi.fn();
    global.fetch = fetchMock;
    mockGetAlerts.mockResolvedValue([]);
    mockRequestStatusSnapshot.mockResolvedValue(undefined);
    mockGetSessions.mockResolvedValue([
      { id: "phrase-one", title: "t", messageCount: 0, status: "idle", hasUnread: false },
    ] as SessionListItem[]);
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

  it("CB-1 the half-lease throttle gates every leg — no cache mirror within the 15s window (FC-6 per-delta discipline)", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);
    // The mirror counter spies the QueryClient's setQueryData — the
    // cache-mirror leg's one observable write (inferred typing, so the
    // spy keeps the QueryClient's own signature).
    const mirrorSpy = vi.spyOn(qc, "setQueryData");
    const mirrorCalls = () =>
      mirrorSpy.mock.calls.filter((c) => JSON.stringify(c[0]) === '["sessions","ws-1"]').length;

    // Latch via the watcher's busy delta (the entry's ordering id: 10).
    // The delta is itself user-stream evidence: it arms the lease, so
    // an immediate confirm is correctly suppressed — park the entry
    // half-a-window stale (15.5s, still inside the 30s lease, so no
    // recheck can fire) to make the first confirm ELIGIBLE.
    pushWatcherDelta(stream, 10, "busy");
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");
    const afterLatch = mirrorCalls();
    expect(afterLatch).toBeGreaterThanOrEqual(1); // the busy delta's own mirror
    // A confirm within the window of the delta's own lease stamp is
    // throttled — nothing runs.
    await confirm();
    await flush();
    expect(mirrorCalls()).toBe(afterLatch);

    await advanceHealthy(stream, 15_500);
    // First ELIGIBLE confirm: the write + every side-effect leg run
    // (the mirror fires once).
    await confirm();
    await flush();
    expect(mirrorCalls()).toBe(afterLatch + 1);

    // The repeat confirm inside the window: NOTHING runs — not the
    // state write, not the wipe-memory clear, not the un-abort, not
    // the sessions-cache mirror (the O(sessions) rebuild + structural
    // compare the per-delta cadence must never pay).
    await confirm();
    await confirm();
    await flush();
    expect(mirrorCalls()).toBe(afterLatch + 1);

    // Past the half-lease window the live evidence re-arms again.
    await advanceHealthy(stream, 15_500);
    await confirm();
    await flush();
    expect(mirrorCalls()).toBe(afterLatch + 2);
    // The lease stayed armed the whole time — no recheck POST ever fired.
    expect(mockRequestStatusSnapshot).not.toHaveBeenCalled();
  });

  it("CB-2 a delta-confirmed entry keeps its ordering id across a confirm — the authority still governs (D10)", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);

    // The turn-start transition: confirmEventId = 10 (the delta's
    // broker id).
    pushWatcherDelta(stream, 10, "busy");
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");

    // Live contract-stream evidence confirms — but only PAST the
    // half-lease window (the gate-open advance: 15.5s of healthy
    // ticks; still inside the 30s lease, so no recheck can fire). The
    // preservation write then actually LANDS and the entry KEEPS its
    // delta-confirmed ordering id (a confirm carries no user-stream
    // id; it never immunizes the entry against the authority) — inside
    // the window the gate would suppress the write and this pin would
    // pass without exercising its named scenario.
    await advanceHealthy(stream, 15_500);
    await confirm();
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");

    // A degraded flight whose cursor (12) supersedes the entry's
    // evidence (10) still removes it: the removal path's governing
    // condition (confirmEventId ≤ cursor) holds exactly because the
    // confirm preserved the id.
    pushIdleFlight(stream, 20, 12);
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("no");

    // CB-5 the heal: the next live-evidence confirm re-latches what
    // the flight removed (the away/return leg's engine — the entry is
    // gone, so the throttle's fresh-entry arm does not suppress it).
    await confirm();
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");
  });

  it("CB-3 a REST-seeded entry (confirmEventId 0, the overlay convention) is governed after a confirm too", async () => {
    vi.useFakeTimers();
    mockGetSessions.mockResolvedValue([
      { id: "phrase-one", title: "t", messageCount: 0, status: "busy", hasUnread: false },
    ] as SessionListItem[]);
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);
    // The mount-time seed latched the busy row (confirmEventId 0).
    expect(screen.getByTestId("busy").textContent).toBe("yes");

    // Gate-open advance (CB-2's reasoning applies identically: inside
    // the window the seed's own stamp suppresses the confirm and the
    // pin would pass vacuously — the preservation of the 0 stamp is
    // what the removal below must test). Still inside the 30s lease,
    // so no recheck can fire.
    await advanceHealthy(stream, 15_500);
    await confirm();
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");

    // Any answered flight (cursor ≥ 0) governs a 0-stamped entry: the
    // degraded answer removes it.
    pushIdleFlight(stream, 20, 1);
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("no");
    // And the heal re-latches from live evidence.
    await confirm();
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");
  });

  it("CB-4 the #786 un-abort — live evidence for a running turn clears the interrupted marker", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);

    // The turn was aborted mid-flight: the interrupted marker latches
    // (and the badge dropped with the abort).
    pushWatcherDelta(stream, 10, "aborted");
    await flush();
    expect(screen.getByTestId("aborted").textContent).toBe("yes");
    expect(screen.getByTestId("busy").textContent).toBe("no");

    // Live contract-stream evidence says a turn is running again —
    // the marker dies and the badge re-latches.
    await confirm();
    await flush();
    expect(screen.getByTestId("aborted").textContent).toBe("no");
    expect(screen.getByTestId("busy").textContent).toBe("yes");
  });

  it("CB-6 the un-abort rides ABOVE the throttle gate — a fresh entry never blocks the marker's clearing (the post-abort turn ends inside the window)", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);

    // The turn was aborted mid-flight: the interrupted marker latches
    // (and the busy entry drops with the abort).
    pushWatcherDelta(stream, 10, "aborted");
    await flush();
    expect(screen.getByTestId("aborted").textContent).toBe("yes");

    // The degraded-user-stream corner's fresh-entry path: a BUSY flight
    // (the presence authority answering derived_busy:true for the live
    // session) re-latches a FRESH entry (confirmedAt now) WITHOUT any
    // un-abort of its own — the flight latch touches busy state only.
    pushBusyFlight(stream, 20, 12);
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");
    expect(screen.getByTestId("aborted").textContent).toBe("yes");

    // A confirm INSIDE the 15s window of the fresh flight's stamp: the
    // gate suppresses the write-bearing legs, but the un-abort rides
    // above the gate — the marker MUST die (the pre-hoist regression
    // left it alive: a post-abort turn ending inside the window
    // rendered "Session was interrupted" on a completed turn).
    await confirm();
    await flush();
    expect(screen.getByTestId("aborted").textContent).toBe("no");
    expect(screen.getByTestId("busy").textContent).toBe("yes");
  });
});
