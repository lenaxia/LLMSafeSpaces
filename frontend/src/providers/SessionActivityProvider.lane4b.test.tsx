// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// design 0073 lane 4b — issue #2151 Option 5's staleness-contract pins
// for the frontend legs (phase-1 state audit finding D6), with
// injected clocks (fake timers + the pushed stream):
//
//   PS-1  pills/ChatPage ≤5s TYPICAL: a status transition reaches a
//         connected pill within 5s — the watcher's 2s poll cadence
//         (modeled as the delta's delivery at the poll boundary) plus
//         the broker/dispatch lag. The born-red half of PS-1 lives at
//         the watcher (api/internal/handlers/proxy_presence_watcher:
//         no delta source exists on pre-lane main); this pin owns the
//         CONSUMER leg — the provider applies the delta and flips the
//         pill with no lease/snapshot dependency.
//   PS-2  ≤35s WORST: a MISSED delta heals via the lease recheck
//         within 35s — lease 30s + sweep 2.5s + the re-sourced flight
//         (one indexed SQL read) + dispatch. BORN RED on pre-lane
//         main: the 90s lease cannot fire a recheck inside 35s, so
//         the badge is still latched when the pin's bound arrives.

import { act, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { SessionActivityProvider, useIsSessionBusy } from "./SessionActivityProvider";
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

// The lease's authoritative recheck surface (the re-sourced flight).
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
// while the watcher's cadence and the lease sweep tick underneath.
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

// flush gives React's scheduler (MessageChannel-based, unfaked by fake
// timers) one deterministic act window — the broker→dispatch lag the
// 5s budget carries. Counted against the pin's clock (50ms).
async function flush() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(50);
  });
}

function SessionsProbe() {
  useQuery({
    queryKey: ["sessions", "ws-1"],
    queryFn: () => mockGetSessions("ws-1"),
  });
  const busy = useIsSessionBusy("phrase-one");
  return <span data-testid="busy">{busy ? "yes" : "no"}</span>;
}

function renderProbe() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <SessionActivityProvider>
          <SessionsProbe />
        </SessionActivityProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// pushWatcherDelta models the watcher's emission: the delta lands at
// the poll boundary carrying the lane's payload shape (the phrase on
// the wire, harness id + turn_seq/state_since idempotency keys
// additive — the duplicate-safety content belt).
function pushWatcherDelta(
  stream: ReturnType<typeof pushedReader>,
  id: number,
  status: "busy" | "idle",
  turnSeq = 3,
) {
  stream.push(`id: ${id}\ndata: {"event_id":${id},"type":"session.status","workspace_id":"ws-1","session_id":"phrase-one","status":"${status}","data":{"internal_session_id":"h-1","turn_seq":${turnSeq},"state_since":"2026-12-08T00:00:00Z"}}\n\n`);
}

// pushIdleFlight is the re-sourced recheck's answer: the authoritative
// session_presence read reports the session idle at cursor `cursor`.
function pushIdleFlight(stream: ReturnType<typeof pushedReader>, id: number, cursor: number) {
  stream.push(`id: ${id}\ndata: {"event_id":${id},"type":"session.status.snapshot_begin","workspace_id":"ws-1","snapshot_id":"f-l4b"}\n\n`);
  stream.push(`id: ${id + 1}\ndata: {"event_id":${id + 1},"type":"session.status.snapshot","workspace_id":"ws-1","snapshot_id":"f-l4b","data":{"cursor":${cursor},"sessions":[{"session_id":"phrase-one","internal_session_id":"h-1","derived_busy":false}]}}\n\n`);
  stream.push(`id: ${id + 2}\ndata: {"event_id":${id + 2},"type":"session.status.snapshot_complete","workspace_id":"ws-1","snapshot_id":"f-l4b","snapshot_ok":true}\n\n`);
}

describe("SessionActivityProvider — lane 4b staleness contract (issue #2151 PS-1/PS-2)", () => {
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

  it("PS-1 a status transition reaches a connected pill within 5s (watcher poll + broker + dispatch)", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(screen.getByTestId("busy").textContent).toBe("no");

    // The turn starts on the pod at t=0 (relative to now). The
    // watcher's ONE 2s poll per replica is the only lag before the
    // delta: deliver it at the poll boundary.
    let elapsed = 0;
    await advanceHealthy(stream, 2_000);
    elapsed += 2_000;
    pushWatcherDelta(stream, 10, "busy");
    await flush();
    elapsed += 50;

    // The pill flipped — no lease expiry, no snapshot flight, the
    // delta alone (the typical path: publish + watcher + broker).
    expect(screen.getByTestId("busy").textContent).toBe("yes");
    // And it did so inside the 5s typical bound.
    expect(elapsed).toBeLessThanOrEqual(5_000);
    expect(mockRequestStatusSnapshot).not.toHaveBeenCalled();
  });

  it("PS-2 a missed delta heals via the lease recheck within 35s (born red on the 90s lease)", async () => {
    vi.useFakeTimers();
    renderProbe();
    await vi.advanceTimersByTimeAsync(1_000);

    // The turn ends on the pod, but the delta is MISSED (broker drop /
    // API restart seed window — never delivered on this stream): latch
    // busy first, then swallow the confirming idle.
    pushWatcherDelta(stream, 5, "busy", 2);
    await flush();
    expect(screen.getByTestId("busy").textContent).toBe("yes");
    expect(mockRequestStatusSnapshot).not.toHaveBeenCalled();

    // The heal loop: the lease expires at 30s, the 2.5s sweep detects
    // it, ONE recheck POST fires, and the re-sourced flight answers
    // idle. Everything must converge inside the 35s worst-case bound.
    let elapsed = 0;
    let flightPushed = false;
    let cleared = false;
    while (elapsed < 35_000 && !cleared) {
      await advanceHealthy(stream, 2_500);
      elapsed += 2_500;
      if (!flightPushed && mockRequestStatusSnapshot.mock.calls.length > 0) {
        // The re-sourced flight: one indexed session_presence read —
        // the answer lands on the stream (ms after the POST).
        flightPushed = true;
        pushIdleFlight(stream, 20, 22);
      }
      await flush();
      elapsed += 50;
      cleared = screen.getByTestId("busy").textContent === "no";
    }

    expect(cleared).toBe(true);
    expect(elapsed).toBeLessThanOrEqual(35_000);
    // One recheck per lease window — the heal, not a hammer.
    expect(mockRequestStatusSnapshot.mock.calls.length).toBe(1);
    expect(mockRequestStatusSnapshot.mock.calls[0]![0]).toBe("ws-1");
  });
});
