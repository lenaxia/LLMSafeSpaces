import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { SessionQuota } from "../../api/workspaces";

// S8 (settings audit F22, 03 §2 "Session quota caps"): the owner's
// 2026-12-21 ruling — the session limits are CLEARLY DISPLAYED in the UX.
// The strip renders GET /workspaces/:id/session-quota in the session list.

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    getSessionQuota: vi.fn(),
  },
}));

import { workspacesApi } from "../../api/workspaces";
import { SessionQuotaStrip } from "./SessionQuotaStrip";

const getQuota = vi.mocked(workspacesApi.getSessionQuota);

function quota(over: Partial<SessionQuota> = {}): SessionQuota {
  return {
    maxTopLevelSessions: 75,
    topLevelSessions: 12,
    maxWorkerSessions: 25,
    workerSessions: 3,
    creationDisabled: false,
    ...over,
  };
}

function renderStrip(props: { workspaceId?: string; sessionCount?: number } = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const ui = (p: { sessionCount?: number }) => (
    <QueryClientProvider client={qc}>
      <SessionQuotaStrip workspaceId={props.workspaceId ?? "ws-1"} sessionCount={p.sessionCount ?? 0} />
    </QueryClientProvider>
  );
  const r = render(ui({ sessionCount: props.sessionCount }));
  return { ...r, rerenderWith: (sessionCount: number) => r.rerender(ui({ sessionCount })) };
}

describe("SessionQuotaStrip", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("shows both caps with their live counts", async () => {
    getQuota.mockResolvedValue(quota());
    renderStrip();
    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveTextContent("Sessions 12/75");
    expect(strip).toHaveTextContent("Workers 3/25");
    expect(getQuota).toHaveBeenCalledWith("ws-1");
  });

  it("shows each cap's count, including the retention caps the top-level count excludes (S8)", async () => {
    getQuota.mockResolvedValue(
      quota({
        topLevelSessions: 4,
        maxRetainedWorkerSessions: 50,
        retainedWorkerSessions: 50,
        maxRoutineSessions: 25,
        routineSessions: 10,
      }),
    );
    renderStrip();
    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveTextContent("Sessions 4/75 · Workers 3/25 · Kept workers 50/50 · Routine sessions 10/25");
    expect(screen.getByTestId("session-quota-sessions")).toHaveTextContent("Sessions 4/75");
    expect(screen.getByTestId("session-quota-kept-workers")).toHaveTextContent("Kept workers 50/50");
    expect(screen.getByTestId("session-quota-routines")).toHaveTextContent("Routine sessions 10/25");
    expect(strip).toHaveAttribute("data-state", "ok");
  });

  it("leaves out a retention class the server does not report", async () => {
    getQuota.mockResolvedValue(quota());
    renderStrip();
    await screen.findByTestId("session-quota");
    expect(screen.queryByTestId("session-quota-kept-workers")).toBeNull();
    expect(screen.queryByTestId("session-quota-routines")).toBeNull();
  });

  it("shows a retention cap without a count when its count is unreadable", async () => {
    getQuota.mockResolvedValue(
      quota({ degraded: true, maxRetainedWorkerSessions: 50, maxRoutineSessions: 25 }),
    );
    renderStrip();
    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveAttribute("data-state", "degraded");
    expect(strip).toHaveTextContent("Kept workers max 50");
    expect(strip).toHaveTextContent("Routine sessions max 25");
    expect(strip).toHaveTextContent("counts unavailable");
  });

  it("flags the cap when creation is disabled, with the server's reason", async () => {
    getQuota.mockResolvedValue(
      quota({
        topLevelSessions: 75,
        creationDisabled: true,
        reason: "max top-level sessions reached — delete sessions to make room",
      }),
    );
    renderStrip();
    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveAttribute("data-state", "full");
    expect(strip).toHaveTextContent("Sessions 75/75");
    expect(screen.getByTestId("session-quota-reason")).toHaveTextContent(
      "max top-level sessions reached — delete sessions to make room",
    );
  });

  it("says so when the counts are degraded instead of showing a silent number", async () => {
    getQuota.mockResolvedValue(quota({ degraded: true, topLevelSessions: 0 }));
    renderStrip();
    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveAttribute("data-state", "degraded");
    expect(strip).toHaveTextContent("counts unavailable");
    expect(strip).toHaveTextContent("max 75");
    expect(strip).not.toHaveTextContent("0/75");
  });

  it("renders nothing when the quota read fails", async () => {
    getQuota.mockRejectedValue(new Error("boom"));
    const { container } = renderStrip();
    await waitFor(() => expect(getQuota).toHaveBeenCalled());
    expect(container.querySelector('[data-testid="session-quota"]')).toBeNull();
  });

  it("refetches when the session count changes (a create or delete moves the count)", async () => {
    getQuota.mockResolvedValueOnce(quota({ topLevelSessions: 1 })).mockResolvedValue(quota({ topLevelSessions: 2 }));
    const { rerenderWith } = renderStrip({ sessionCount: 1 });
    expect(await screen.findByTestId("session-quota")).toHaveTextContent("Sessions 1/75");
    rerenderWith(2);
    await waitFor(() => expect(screen.getByTestId("session-quota")).toHaveTextContent("Sessions 2/75"));
  });
});
