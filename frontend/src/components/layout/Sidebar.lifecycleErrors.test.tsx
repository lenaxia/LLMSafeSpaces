/**
 * Sidebar workspace lifecycle failures (coverage audit S5): a refused
 * Suspend / Resume / Refresh compute / Delete (e.g. a 403 workspace-access denial) alerts
 * with the API's reason instead of closing the kebab silently.
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor, render, fireEvent } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Sidebar } from "./Sidebar";
import { AuthProvider } from "../../providers/AuthProvider";
import { ApiClientError } from "../../api/client";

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
    create: vi.fn(),
    activate: vi.fn(),
    ensureSession: vi.fn(),
    getSessions: vi.fn(),
    getSessionsWithTruthState: vi.fn(),
    getStatus: vi.fn().mockResolvedValue(null),
    renameWorkspace: vi.fn(),
    deleteWorkspace: vi.fn(),
    renameSession: vi.fn(),
    suspend: vi.fn(),
    refreshCompute: vi.fn(),
    abortSession: vi.fn(),
  },
}));

vi.mock("../../api/workflows", () => ({
  workspaceWorkflowApi: {
    activeRuns: vi.fn().mockResolvedValue([]),
    sessionOrigins: vi.fn().mockResolvedValue([]),
  },
}));

import { workspacesApi } from "../../api/workspaces";

const FORBIDDEN = new ApiClientError(403, { error: "forbidden: workspace access denied" });

function renderSidebar() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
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

function listWorkspace(phase: string) {
  (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
    items: [{ id: "ws-1", name: "My Workspace", phase, userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
    pagination: { limit: 20, offset: 0, total: 1 },
  });
}

async function openWorkspaceKebab() {
  await waitFor(() => expect(screen.getByText("My Workspace")).toBeInTheDocument());
  // [0] = the workspace row's kebab.
  fireEvent.click(screen.getAllByLabelText("Actions")[0]!);
}

describe("Sidebar — workspace lifecycle failures alert", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [],
      recovering: false,
      unknownFresh: 0,
    });
  });

  it("Suspend rejected with 403 alerts with the API's reason", async () => {
    listWorkspace("Active");
    (workspacesApi.suspend as ReturnType<typeof vi.fn>).mockRejectedValue(FORBIDDEN);
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});

    renderSidebar();
    await openWorkspaceKebab();
    fireEvent.click(screen.getByText("Suspend"));

    await waitFor(() => {
      expect(alertSpy).toHaveBeenCalledWith("Failed to suspend workspace: forbidden: workspace access denied");
    });
    alertSpy.mockRestore();
  });

  it("Resume rejected with 403 alerts with the API's reason", async () => {
    listWorkspace("Suspended");
    (workspacesApi.activate as ReturnType<typeof vi.fn>).mockRejectedValue(FORBIDDEN);
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});

    renderSidebar();
    await openWorkspaceKebab();
    fireEvent.click(screen.getByText("Resume"));

    await waitFor(() => {
      expect(alertSpy).toHaveBeenCalledWith("Failed to resume workspace: forbidden: workspace access denied");
    });
    alertSpy.mockRestore();
  });

  it("Refresh compute rejected with 403 alerts with the API's reason", async () => {
    listWorkspace("Active");
    (workspacesApi.refreshCompute as ReturnType<typeof vi.fn>).mockRejectedValue(FORBIDDEN);
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});

    renderSidebar();
    await openWorkspaceKebab();
    fireEvent.click(screen.getByText("Refresh compute"));
    fireEvent.click(await screen.findByRole("button", { name: "Refresh compute" }));

    await waitFor(() => {
      expect(alertSpy).toHaveBeenCalledWith("Failed to refresh compute for workspace: forbidden: workspace access denied");
    });
    alertSpy.mockRestore();
  });

  it("Delete rejected without an API body falls back to a generic alert", async () => {
    listWorkspace("Active");
    (workspacesApi.deleteWorkspace as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("network down"));
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});

    renderSidebar();
    await openWorkspaceKebab();
    fireEvent.click(screen.getByText("Delete"));
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));

    await waitFor(() => {
      expect(alertSpy).toHaveBeenCalledWith("Failed to delete workspace.");
    });
    alertSpy.mockRestore();
  });
});
