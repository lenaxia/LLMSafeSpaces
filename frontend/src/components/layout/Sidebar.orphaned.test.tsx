/**
 * Session anti-entropy S5: the sidebar's "Orphaned (n)" group. The rows
 * come from GET /sessions/orphaned (history-bearing sessions the agent
 * no longer has, probe-confirmed by the reconcile pass). They leave the
 * main list for the group, which is collapsed by default, and the
 * group's one-click Purge posts the purge (no ids: every orphaned row)
 * and refetches the list, the sessions and the quota.
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor, render, fireEvent } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Sidebar } from "./Sidebar";
import { AuthProvider } from "../../providers/AuthProvider";

vi.mock("../../api/auth", () => ({
  authApi: {
    me: vi.fn().mockResolvedValue({ id: "u1", username: "alice", email: "a@b.com", role: "user", active: true }),
  },
}));

vi.mock("../../api/orgs", () => ({
  orgsApi: {
    list: vi.fn().mockResolvedValue([]),
  },
}));

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    list: vi.fn(),
    create: vi.fn().mockResolvedValue({ id: "ws-new", name: "new-ws" }),
    activate: vi.fn().mockResolvedValue({ resumed: "ws-1" }),
    ensureSession: vi.fn().mockResolvedValue({ sessionId: "sess-1", workspaceId: "ws-1" }),
    getSessions: vi.fn(),
    getSessionsWithTruthState: vi.fn(),
    getOrphanedSessions: vi.fn(),
    purgeOrphanedSessions: vi.fn(),
    getSessionQuota: vi.fn(),
    renameWorkspace: vi.fn().mockResolvedValue(undefined),
    deleteWorkspace: vi.fn().mockResolvedValue(undefined),
    deleteSession: vi.fn().mockResolvedValue(undefined),
    abortSession: vi.fn().mockResolvedValue(undefined),
    renameSession: vi.fn().mockResolvedValue(undefined),
    setSessionArchived: vi.fn().mockResolvedValue(undefined),
    suspend: vi.fn().mockResolvedValue(undefined),
  },
}));

vi.mock("../../api/workflows", () => ({
  workspaceWorkflowApi: {
    activeRuns: vi.fn().mockResolvedValue([]),
    sessionOrigins: vi.fn().mockResolvedValue([]),
  },
}));

import { workspacesApi } from "../../api/workspaces";

const mocked = (f: unknown) => f as ReturnType<typeof vi.fn>;

function session(id: string, title: string, extra: Record<string, unknown> = {}) {
  return {
    id, title, messageCount: 40, status: "idle", hasUnread: false, lastMessageAt: "2026-12-26T23:30:00Z",
    ...extra,
  };
}

describe("Sidebar — Orphaned (n) group (session anti-entropy S5)", () => {
  let qc: QueryClient;

  beforeEach(() => {
    vi.clearAllMocks();
    qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    mocked(workspacesApi.list).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Active", userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    mocked(workspacesApi.getSessionQuota).mockResolvedValue({
      maxTopLevelSessions: 75, topLevelSessions: 1, maxWorkerSessions: 25, workerSessions: 0, creationDisabled: false,
    });
    mocked(workspacesApi.getSessionsWithTruthState).mockResolvedValue({
      sessions: [
        session("live-chat-one", "Live work"),
        session("ghost-sub-one", "Audit settings dialogs"),
        session("ghost-sub-two", "Audit quota strip"),
      ],
      recovering: false,
      unknownFresh: 0,
    });
  });

  function renderSidebar() {
    return render(
      <QueryClientProvider client={qc}>
        <AuthProvider>
          <MemoryRouter initialEntries={["/chat/ws-1"]}>
            <Routes>
              <Route path="/chat/:workspaceId" element={<Sidebar />} />
            </Routes>
          </MemoryRouter>
        </AuthProvider>
      </QueryClientProvider>,
    );
  }

  it("renders no group when nothing is orphaned", async () => {
    mocked(workspacesApi.getOrphanedSessions).mockResolvedValue({ sessions: [], count: 0 });
    renderSidebar();
    await waitFor(() => expect(screen.getByText("Live work")).toBeTruthy());
    expect(screen.getByText("Audit settings dialogs")).toBeTruthy();
    expect(screen.queryByTestId("orphaned-group")).toBeNull();
  });

  it("moves orphaned rows out of the main list into the collapsed group", async () => {
    mocked(workspacesApi.getOrphanedSessions).mockResolvedValue({
      sessions: [
        session("ghost-sub-one", "Audit settings dialogs", { orphanedAt: "2026-12-27T22:20:00Z" }),
        session("ghost-sub-two", "Audit quota strip", { orphanedAt: "2026-12-27T22:20:00Z" }),
      ],
      count: 2,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("orphaned-group")).toBeTruthy());
    expect(screen.getByText("Orphaned (2)")).toBeTruthy();
    expect(screen.getByText("Live work")).toBeTruthy();
    // Collapsed by default: the orphaned titles render nowhere.
    expect(screen.queryByText("Audit settings dialogs")).toBeNull();
    expect(screen.queryByText("Audit quota strip")).toBeNull();

    fireEvent.click(screen.getByLabelText("Expand orphaned sessions"));
    expect(screen.getAllByTestId("orphaned-session")).toHaveLength(2);
    expect(screen.getByText("Audit settings dialogs")).toBeTruthy();
  });

  it("one-click purge posts the purge-all and refetches the list", async () => {
    mocked(workspacesApi.getOrphanedSessions)
      .mockResolvedValueOnce({
        sessions: [session("ghost-sub-one", "Audit settings dialogs", { orphanedAt: "2026-12-27T22:20:00Z" })],
        count: 1,
      })
      .mockResolvedValue({ sessions: [], count: 0 });
    mocked(workspacesApi.purgeOrphanedSessions).mockResolvedValue({ purged: ["ghost-sub-one"], skipped: [], remaining: 0 });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("orphaned-purge")).toBeTruthy());

    fireEvent.click(screen.getByTestId("orphaned-purge"));
    await waitFor(() => expect(workspacesApi.purgeOrphanedSessions).toHaveBeenCalledWith("ws-1"));
    await waitFor(() => expect(screen.queryByTestId("orphaned-group")).toBeNull());
    expect(mocked(workspacesApi.getOrphanedSessions).mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("shows a failed purge instead of swallowing it", async () => {
    mocked(workspacesApi.getOrphanedSessions).mockResolvedValue({
      sessions: [session("ghost-sub-one", "Audit settings dialogs", { orphanedAt: "2026-12-27T22:20:00Z" })],
      count: 1,
    });
    mocked(workspacesApi.purgeOrphanedSessions).mockRejectedValue(new Error("503"));
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("orphaned-purge")).toBeTruthy());
    fireEvent.click(screen.getByTestId("orphaned-purge"));
    await waitFor(() => expect(screen.getByTestId("orphaned-purge-error")).toBeTruthy());
    expect(screen.getByTestId("orphaned-group")).toBeTruthy();
  });
});
