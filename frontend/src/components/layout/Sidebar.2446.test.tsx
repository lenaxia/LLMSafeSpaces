import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Sidebar } from "./Sidebar";
import { AuthProvider } from "../../providers/AuthProvider";

// Issue #2446 — pin: the MISSING-INDICATOR shape at the session picker.
//
// The sidebar's session list is the picker where session selections
// happen (clicking a row navigates to /chat/:ws/:sess and drives the
// history load). Pre-fix the workspace ROW header showed the raw phase
// text (Sidebar.tsx:578) but the PICKER itself — the list the user
// actually selects from — carried no readiness state: during a boot or
// refresh window it read "Loading..." or "No sessions yet" with no
// reason visible.
//
// The required behavior: the API's own `phase` vocabulary renders in
// the picker, pre-emptively, wherever the selections happen.
//
// Born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run): pre-fix no
// workspace-readiness-indicator existed in the picker.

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

describe("Sidebar — session picker readiness (#2446)", () => {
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

  it("pin (missing-indicator): the session picker renders the workspace phase where the selections happen", async () => {
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Resuming", userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
        { id: "sess-1", title: "Clone lenaxia/llmsafespaces", messageCount: 3, status: "idle", hasUnread: false },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await waitFor(() => {
      expect(screen.getByText("Clone lenaxia/llmsafespaces")).toBeInTheDocument();
    });
    // The picker's readiness indicator: the API's own phase vocabulary,
    // rendered pre-emptively where the selection rows live.
    const indicator = screen.getByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Resuming");
    expect(indicator).toHaveTextContent("Resuming");
  });

  it("ready: no readiness indicator in the picker", async () => {
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Active", userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
        { id: "sess-1", title: "Clone lenaxia/llmsafespaces", messageCount: 3, status: "idle", hasUnread: false },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await waitFor(() => {
      expect(screen.getByText("Clone lenaxia/llmsafespaces")).toBeInTheDocument();
    });
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();
  });
});
