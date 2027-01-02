import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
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
    getSessionQuota: vi.fn(),
    getStatus: vi.fn().mockResolvedValue(null),
    renameWorkspace: vi.fn().mockResolvedValue(undefined),
    deleteWorkspace: vi.fn().mockResolvedValue(undefined),
    renameSession: vi.fn().mockResolvedValue(undefined),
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

// S8 (settings audit F22 / 03 §2): the session-quota caps are visible in
// the session list (the owner's 2026-12-21 "CLEARLY DISPLAYED" ruling).
describe("Sidebar — session quota in the session list", () => {
  let qc: QueryClient;

  beforeEach(() => {
    vi.clearAllMocks();
    qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  });

  function renderSidebar() {
    return render(
      <QueryClientProvider client={qc}>
        <AuthProvider>
          <MemoryRouter initialEntries={["/chat/ws-1/sess-1"]}>
            <Sidebar />
          </MemoryRouter>
        </AuthProvider>
      </QueryClientProvider>,
    );
  }

  it("shows both caps with their live counts above the expanded workspace's sessions", async () => {
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Active", userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [{ id: "sess-1", title: "First", messageCount: 3, status: "idle", hasUnread: false }],
      recovering: false,
      unknownFresh: 0,
    });
    (workspacesApi.getSessionQuota as ReturnType<typeof vi.fn>).mockResolvedValue({
      maxTopLevelSessions: 75,
      topLevelSessions: 1,
      maxWorkerSessions: 25,
      workerSessions: 0,
      creationDisabled: false,
    });

    renderSidebar();

    const strip = await screen.findByTestId("session-quota");
    expect(strip).toHaveTextContent("Sessions 1/75");
    expect(strip).toHaveTextContent("Workers 0/25");
    expect(workspacesApi.getSessionQuota).toHaveBeenCalledWith("ws-1");
    // It sits in the session list, alongside the rows.
    expect(screen.getByText("First")).toBeInTheDocument();
  });
});
