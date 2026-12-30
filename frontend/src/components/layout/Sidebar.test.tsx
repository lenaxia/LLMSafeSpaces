import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, render, act, waitFor, fireEvent } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Sidebar } from "./Sidebar";
import { AuthProvider } from "../../providers/AuthProvider";

vi.mock("../../api/auth", () => ({
  authApi: {
    me: vi.fn().mockResolvedValue({ id: "u1", username: "alice", email: "a@b.com", role: "user", active: true }),
  },
}));

let mockIsSessionBusy = (_sid: string) => false;
let mockIsSessionUnread = (_sid: string) => false;
let mockWorkspaceBusyCount = (_wsid: string) => 0;
let mockWorkspaceHung = (_wsid: string) => false;
let mockSessionPendingActions = (): Set<string> => new Set<string>();

vi.mock("../../providers/SessionActivityProvider", () => ({
  useIsSessionAborted: () => false,
  useIsSessionBusy: (sid: string) => mockIsSessionBusy(sid),
  useAnySessionBusy: (sids: string[]) => sids.some((sid) => mockIsSessionBusy(sid)),
  useIsSessionUnread: (sid: string) => mockIsSessionUnread(sid),
  useWorkspaceBusyCount: (wsid: string) => mockWorkspaceBusyCount(wsid),
  useWorkspaceHung: (wsid: string) => mockWorkspaceHung(wsid),
  useClearPendingUnread: () => () => {},
  useIsSessionPendingAction: () => false,
  useSessionPendingActions: () => mockSessionPendingActions(),
  useAddPendingAction: () => () => {},
  useRemovePendingAction: () => () => {},
  useAddPendingQuestion: () => () => {},
  useAddPendingPermission: () => () => {},
  usePendingQuestionsForSession: () => [],
  usePendingPermissionsForSession: () => [],
  useClearSessionPendingPrompts: () => () => {},
  useSessionStatus: (sid: string) => {
    if (mockSessionPendingActions().has(sid)) return "pending_input";
    if (mockIsSessionBusy(sid)) return "busy";
    if (mockIsSessionUnread(sid)) return "unread";
    return "idle";
  },
  SessionActivityProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    list: vi.fn().mockResolvedValue({
      items: [
        { id: "ws-1", name: "alpha", phase: "Active", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    }),
    create: vi.fn().mockResolvedValue({ id: "ws-new", name: "new-ws" }),
    activate: vi.fn().mockResolvedValue({ resumed: "ws-1" }),
    suspend: vi.fn().mockResolvedValue(undefined),
    refreshCompute: vi.fn().mockResolvedValue({ restartGeneration: 1 }),
    ensureSession: vi.fn().mockResolvedValue({ sessionId: "sess-1", workspaceId: "ws-1" }),
    getSessions: vi.fn().mockResolvedValue([
      { id: "sess-1", title: "My session", messageCount: 3, status: "idle" },
    ]),
    getSessionsWithTruthState: vi.fn().mockResolvedValue({
      sessions: [{ id: "sess-1", title: "My session", messageCount: 3, status: "idle" }],
      recovering: false,
      unknownFresh: 0,
    }),
    renameWorkspace: vi.fn().mockResolvedValue(undefined),
    deleteWorkspace: vi.fn().mockResolvedValue(undefined),
    renameSession: vi.fn().mockResolvedValue(undefined),
    deleteSession: vi.fn().mockResolvedValue(undefined),
  },
}));

vi.mock("../../api/workflows", () => ({
  workspaceWorkflowApi: {
    activeRuns: vi.fn().mockResolvedValue([]),
    sessionOrigins: vi.fn().mockResolvedValue([]),
  },
}));

vi.mock("../../api/orgs", () => ({
  orgsApi: {
    list: vi.fn().mockResolvedValue([]),
  },
}));

import { workspacesApi } from "../../api/workspaces";
import { ApiClientError } from "../../api/client";

function renderSidebar() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return {
    qc,
    ...render(
      <QueryClientProvider client={qc}>
        <AuthProvider>
          <MemoryRouter>
            <Sidebar />
          </MemoryRouter>
        </AuthProvider>
      </QueryClientProvider>,
    ),
  };
}

describe("Sidebar", () => {
  it("renders app title", async () => {
    renderSidebar();
    expect(await screen.findByText("Safe Space")).toBeInTheDocument();
  });

  it("renders username", async () => {
    renderSidebar();
    expect(await screen.findByText("alice")).toBeInTheDocument();
  });

  it("renders workspace list", async () => {
    renderSidebar();
    expect(await screen.findByText("alpha")).toBeInTheDocument();
  });

  it("renders settings button", async () => {
    renderSidebar();
    expect(await screen.findByLabelText("Settings")).toBeInTheDocument();
  });

  it("renders logout button", async () => {
    renderSidebar();
    expect(await screen.findByLabelText("Log out")).toBeInTheDocument();
  });

  it("renders kebab menu for workspace", async () => {
    renderSidebar();
    const kebabButtons = await screen.findAllByLabelText("Actions");
    expect(kebabButtons.length).toBeGreaterThanOrEqual(1);
  });

  it("groups refresh, suspend, and delete under a Lifecycle section", async () => {
    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();

    expect(await screen.findByText("Lifecycle")).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Refresh compute" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Suspend" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Delete" })).toBeInTheDocument();
  });
});

describe("Sidebar — D6 hung badge (#998)", () => {
  beforeEach(() => {
    mockWorkspaceHung = (_wsid: string) => false;
    mockWorkspaceBusyCount = (_wsid: string) => 0;
  });

  // The sidebar auto-expands every workspace group on load; the badge
  // (and the collapsed busy dot it replaces) renders only when the
  // group is collapsed — collapse it first, as a user would.
  async function collapseAlpha() {
    expect(await screen.findByText("alpha")).toBeInTheDocument();
    fireEvent.click(screen.getByText("alpha"));
  }

  it("shows the amber hung badge when the workspace is hung", async () => {
    mockWorkspaceHung = (wsid: string) => wsid === "ws-1";
    renderSidebar();
    await collapseAlpha();
    expect(await screen.findByTestId("hung-badge")).toBeInTheDocument();
  });

  it("replaces the busy indicator while hung", async () => {
    mockWorkspaceHung = (wsid: string) => wsid === "ws-1";
    mockWorkspaceBusyCount = (_wsid: string) => 2;
    renderSidebar();
    await collapseAlpha();
    expect(await screen.findByTestId("hung-badge")).toBeInTheDocument();
    expect(screen.queryByTestId("busy-indicator")).not.toBeInTheDocument();
  });

  it("shows the busy indicator (not the hung badge) for busy-but-healthy workspaces", async () => {
    mockWorkspaceBusyCount = (_wsid: string) => 2;
    renderSidebar();
    await collapseAlpha();
    expect(screen.queryByTestId("hung-badge")).not.toBeInTheDocument();
  });

  it("shows no badge at all for idle workspaces", async () => {
    renderSidebar();
    await collapseAlpha();
    expect(screen.queryByTestId("hung-badge")).not.toBeInTheDocument();
    expect(screen.queryByTestId("busy-indicator")).not.toBeInTheDocument();
  });
});

describe("Sidebar — workspace refresh compute", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("shows a confirm dialog before refreshing and refreshes on confirm", async () => {
    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();

    // Clicking the kebab item opens the confirm dialog (does not refresh yet).
    (await screen.findByRole("menuitem", { name: "Refresh compute" })).click();
    expect(await screen.findByText("Refresh compute?")).toBeInTheDocument();
    expect(workspacesApi.refreshCompute).not.toHaveBeenCalled();

    // Confirming in the dialog triggers the refresh.
    (await screen.findByRole("button", { name: "Refresh compute" })).click();
    await screen.findByText("alpha");
    expect(workspacesApi.refreshCompute).toHaveBeenCalledWith("ws-1");
  });

  it("a confirmed refresh invalidates the workspaces list and renders the fresh phase (pin d)", async () => {
    // The owner-facing half of the refresh contract: the mutation's
    // onSuccess invalidation refetches ["workspaces"], and the fresh
    // phase (here: the recycle's Creating) renders without a manual
    // reload. The .15 incident's silent half was backend-side (the
    // starved phase machine never transitioned); this pin guards the
    // frontend half of the loop end-to-end.
    const list = workspacesApi.list as unknown as ReturnType<typeof vi.fn>;
    list.mockResolvedValueOnce({
      items: [
        { id: "ws-1", name: "alpha", phase: "Active", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    }).mockResolvedValueOnce({
      items: [
        { id: "ws-1", name: "alpha", phase: "Creating", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    });

    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();
    (await screen.findByRole("menuitem", { name: "Refresh compute" })).click();
    (await screen.findByRole("button", { name: "Refresh compute" })).click();

    expect(await screen.findByText("Creating")).toBeInTheDocument();
    // the post-refresh refetch renders the workspace's new phase without a manual reload
    expect(list.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("does not refresh compute when the confirm dialog is cancelled", async () => {
    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();

    (await screen.findByRole("menuitem", { name: "Refresh compute" })).click();
    expect(await screen.findByText("Refresh compute?")).toBeInTheDocument();

    (await screen.findByRole("button", { name: "Cancel" })).click();

    expect(workspacesApi.refreshCompute).not.toHaveBeenCalled();
  });

  it("new workspace button creates immediately without dialog", async () => {
    renderSidebar();
    const btn = await screen.findByLabelText("New workspace (default image)");
    expect(btn).toBeInTheDocument();
    // No dialog should be visible — the button triggers creation directly
    expect(screen.queryByText("New Workspace")).not.toBeInTheDocument();
  });

  it("does not render 'Sessions' subheading", async () => {
    renderSidebar();
    await screen.findByText("alpha");
    expect(screen.queryByText("Sessions")).not.toBeInTheDocument();
  });

  function mockDesktop(isDesktop: boolean) {
    return vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: query.includes("min-width") ? isDesktop : false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }) as unknown as MediaQueryList);
  }

  it("desktop: sidebar is the unchanged resizable 16rem column", async () => {
    const spy = mockDesktop(true);
    try {
      renderSidebar();
      const aside = await screen.findByLabelText("Navigation");
      expect(aside.className).toContain("resize-x");
      expect(aside.className).toContain("max-w-96");
      expect(aside.style.width).toBe("16rem");
    } finally {
      spy.mockRestore();
    }
  });

  it("mobile: sidebar fills the 90vw drawer (no 16rem width / max-w-96 clamp)", async () => {
    const spy = mockDesktop(false);
    try {
      renderSidebar();
      const aside = await screen.findByLabelText("Navigation");
      expect(aside.className).toContain("w-full");
      expect(aside.className).not.toContain("max-w-96");
      expect(aside.className).not.toContain("resize-x");
      expect(aside.style.width).toBe("");
    } finally {
      spy.mockRestore();
    }
  });

  it("sidebar has overflow-x-hidden to prevent horizontal scroll", async () => {
    renderSidebar();
    const scrollContainer = (await screen.findByLabelText("Navigation")).querySelector(".overflow-x-hidden");
    expect(scrollContainer).toBeInTheDocument();
  });
});

describe("Sidebar — session delete", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("calls deleteSession when session kebab delete is confirmed (#814)", async () => {
    const { qc } = renderSidebar();

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "My session", messageCount: 3, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("My session");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    const sessionKebab = kebabButtons[kebabButtons.length - 1]!;
    sessionKebab.click();

    const deleteBtn = await screen.findByText("Delete");
    deleteBtn.click();

    // ConfirmDialog opens — click "Delete" in dialog
    await waitFor(() => screen.getByRole("button", { name: "Delete" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Delete" }).pop()!);

    await waitFor(() => {
      expect(workspacesApi.deleteSession).toHaveBeenCalledWith("ws-1", "sess-1");
    });
  });

  it("does not call deleteSession when confirm is cancelled (#814)", async () => {
    const { qc } = renderSidebar();

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Cancel", messageCount: 1, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Cancel");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    const sessionKebab = kebabButtons[kebabButtons.length - 1]!;
    sessionKebab.click();

    const deleteBtn = await screen.findByText("Delete");
    deleteBtn.click();

    // ConfirmDialog opens — click "Cancel"
    await waitFor(() => screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    expect(workspacesApi.deleteSession).not.toHaveBeenCalled();
  });

  it("treats 404 as success on delete (#814)", async () => {
    const { qc } = renderSidebar();

    const err404 = new ApiClientError(404, { error: "not found" });
    (workspacesApi.deleteSession as ReturnType<typeof vi.fn>).mockRejectedValueOnce(err404);

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Will 404", messageCount: 1, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Will 404");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    const sessionKebab = kebabButtons[kebabButtons.length - 1]!;
    sessionKebab.click();

    const deleteBtn = await screen.findByText("Delete");
    deleteBtn.click();

    // ConfirmDialog opens — click "Delete" in dialog
    await waitFor(() => screen.getByRole("button", { name: "Delete" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Delete" }).pop()!);

    await waitFor(() => {
      expect(workspacesApi.deleteSession).toHaveBeenCalledWith("ws-1", "sess-1");
    });
  });

  it("works in sandboxed iframe (ConfirmDialog renders in DOM) (#814)", async () => {
    const { qc } = renderSidebar();

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Cancel", messageCount: 1, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Cancel");

    // window.confirm blocked — ConfirmDialog should still work
    const confirmSpy = vi.spyOn(window, "confirm").mockImplementation(() => { throw new Error("Blocked"); });

    const kebabButtons = await screen.findAllByLabelText("Actions");
    const sessionKebab = kebabButtons[kebabButtons.length - 1]!;
    sessionKebab.click();

    const deleteBtn = await screen.findByText("Delete");
    deleteBtn.click();

    // Dialog must render despite window.confirm being blocked
    await waitFor(() => screen.getByRole("button", { name: "Delete" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Delete" }).pop()!);

    await waitFor(() => {
      expect(workspacesApi.deleteSession).toHaveBeenCalledWith("ws-1", "sess-1");
    });
    confirmSpy.mockRestore();
  });
});

describe("Sidebar — workspace delete", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("calls deleteWorkspace when workspace kebab delete is confirmed (#814)", async () => {
    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();

    (await screen.findByRole("menuitem", { name: "Delete" })).click();

    // ConfirmDialog opens — click "Delete" in dialog
    await waitFor(() => screen.getByRole("button", { name: "Delete" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));

    await waitFor(() => {
      expect(workspacesApi.deleteWorkspace).toHaveBeenCalledWith("ws-1");
    });
  });

  it("does not call deleteWorkspace when the confirm dialog is cancelled (#814)", async () => {
    renderSidebar();
    await screen.findByText("alpha");

    const kebabButtons = await screen.findAllByLabelText("Actions");
    kebabButtons[0]!.click();

    (await screen.findByRole("menuitem", { name: "Delete" })).click();

    // ConfirmDialog opens — click Cancel
    await waitFor(() => screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    expect(workspacesApi.deleteWorkspace).not.toHaveBeenCalled();
  });
});

describe("Sidebar — activity spinner and unread pulsation (US-37.5/37.6)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockIsSessionBusy = (_sid: string) => false;
    mockIsSessionUnread = (_sid: string) => false;
    mockWorkspaceBusyCount = (_wsid: string) => 0;
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [
        { id: "ws-1", name: "alpha", phase: "Active", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-1", title: "Busy session", messageCount: 1, status: "idle" },
      { id: "sess-2", title: "Idle session", messageCount: 2, status: "idle" },
    ],
      recovering: false,
      unknownFresh: 0,
    });
  });

  it("shows spinner for busy session", async () => {
    mockIsSessionBusy = (sid: string) => sid === "sess-1";
    mockWorkspaceBusyCount = (_wsid: string) => 1;

    const { qc } = renderSidebar();

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Busy session", messageCount: 1, status: "idle" },
      { id: "sess-2", title: "Idle session", messageCount: 2, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Busy session");
    const spinners = document.querySelectorAll(".animate-spin");
    expect(spinners.length).toBeGreaterThanOrEqual(1);
  });

  it("applies unread pulse class to unread session", async () => {
    mockIsSessionUnread = (sid: string) => sid === "sess-2";

    const { qc } = renderSidebar();

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Selected", messageCount: 1, status: "idle" },
      { id: "sess-2", title: "Unread session", messageCount: 2, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Unread session");
    const pulsing = document.querySelectorAll(".animate-unread-pulse");
    expect(pulsing.length).toBeGreaterThanOrEqual(1);
  });

  it("shows spinner on collapsed workspace when sessions are busy (#34)", async () => {
    mockWorkspaceBusyCount = (wsid: string) => wsid === "ws-1" ? 2 : 0;

    const { qc } = renderSidebar();

    await screen.findByText("alpha");

qc.setQueryData(["sessions", "ws-1"], {
      sessions: [
      { id: "sess-1", title: "Busy session", messageCount: 1, status: "idle" },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    await screen.findByText("Busy session");

    const collapseButton = screen.getByText("alpha").closest("button")!;
    await collapseButton.click();

    const workspaceButton = screen.getByText("alpha").closest("button")!;
    const blueSpinners = workspaceButton.querySelectorAll("[data-busy]");
    expect(blueSpinners.length).toBe(1);
  });

  // Only top-level (parent) sessions pulsate when they have an unread response.
  // Subtasks (children) stay quiet when done — pulsating every completed
  // subtask is noise. Children still show the blue spinner while busy.
  it("only main-list sessions pulse; nested subtask rows do not pulse when unread (ruling 6)", async () => {
    mockIsSessionUnread = (sid: string) => sid === "sess-parent" || sid === "sess-child";
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-parent", title: "Parent session", messageCount: 2, status: "idle", hasUnread: true },
      { id: "sess-child", parentId: "sess-parent", title: "Child task", messageCount: 1, status: "idle", hasUnread: true },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Parent session");

    // Ruling 6: the subtask nests beneath its parent in the main tree
    // (provenance-only worker grouping) — expand the subtree.
    await act(async () => {
      screen.getByLabelText("Expand subtasks").click();
    });

    await screen.findByText("Child task");

    // The main-list row (depth 0) title pulses; the child row does not.
    const parentTitle = screen.getByText("Parent session");
    const childTitle = screen.getByText("Child task");
    expect(parentTitle.className).toContain("animate-unread-pulse");
    expect(childTitle.className).not.toContain("animate-unread-pulse");
  });

  it("nested subtask still shows blue spinner when busy", async () => {
    mockIsSessionBusy = (sid: string) => sid === "sess-child";
    mockWorkspaceBusyCount = (wsid: string) => wsid === "ws-1" ? 1 : 0;
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-parent", title: "Parent session", messageCount: 2, status: "idle" },
      { id: "sess-child", parentId: "sess-parent", title: "Child task", messageCount: 1, status: "idle" },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Parent session");

    await act(async () => {
      screen.getByLabelText("Expand subtasks").click();
    });

    await screen.findByText("Child task");

    // The child row should contain a blue spinner.
    const childRow = screen.getByText("Child task").closest("div")!;
    const blueSpinners = childRow.querySelectorAll("[data-busy]");
    expect(blueSpinners.length).toBe(1);
  });
});

describe("Sidebar — suspended workspace does not auto-resume", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockIsSessionBusy = (_sid: string) => false;
    mockIsSessionUnread = (_sid: string) => false;
    mockWorkspaceBusyCount = (_wsid: string) => 0;
  });

  it("clicking suspended workspace name does not call activate", async () => {
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [
        { id: "ws-sus", name: "suspended", phase: "Suspended", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("suspended");
    screen.getByText("suspended").closest("button")!.click();

    expect(workspacesApi.activate).not.toHaveBeenCalled();
  });

  it("clicking the resume (Play) button calls activate", async () => {
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [
        { id: "ws-sus", name: "suspended", phase: "Suspended", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("suspended");
    await act(async () => {
      screen.getByLabelText("Resume workspace").click();
    });

    expect(workspacesApi.activate).toHaveBeenCalledWith("ws-sus");
  });
});

describe("Sidebar — pending action indicator", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockIsSessionBusy = (_sid: string) => false;
    mockIsSessionUnread = (_sid: string) => false;
    mockWorkspaceBusyCount = (_wsid: string) => 0;
    mockSessionPendingActions = () => new Set<string>();
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [
        { id: "ws-1", name: "alpha", phase: "Active", userId: "u1", runtime: "python", storageSize: "5Gi", createdAt: "", updatedAt: "" },
      ],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
  });

  it("shows HelpCircle with pulse when session has pending action", async () => {
    mockSessionPendingActions = () => new Set(["sess-pending"]);
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-pending", title: "Needs action", messageCount: 1, status: "idle", hasUnread: false },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Needs action");
    // The title span should pulse when a pending action exists
    const titleSpan = screen.getByText("Needs action");
    expect(titleSpan.className).toContain("animate-unread-pulse");
  });

  it("shows HelpCircle when session is busy AND has pending action (F7 — the bug)", async () => {
    mockIsSessionBusy = (sid: string) => sid === "sess-busy-pending";
    mockWorkspaceBusyCount = (wsid: string) => wsid === "ws-1" ? 1 : 0;
    mockSessionPendingActions = () => new Set(["sess-busy-pending"]);
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-busy-pending", title: "Busy Pending", messageCount: 1, status: "active", hasUnread: false },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Busy Pending");
    const row = screen.getByText("Busy Pending").closest("button")!;
    // HelpCircle (amber) should be present
    expect(row.querySelector(".text-amber-500")).toBeTruthy();
    // BusyIndicator (blue spinner) should NOT be present
    expect(row.querySelector("[data-busy]")).toBeFalsy();
  });

  it("pending subtask indicator bubbles up to the nesting parent row (ruling 6 restores the subtree)", async () => {
    mockSessionPendingActions = () => new Set(["sess-child"]);
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-parent", title: "Parent", messageCount: 1, status: "idle", hasUnread: false },
      { id: "sess-child", parentId: "sess-parent", title: "Child with prompt", messageCount: 0, status: "idle", hasUnread: false },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Parent");

    // Ruling 6: the child nests beneath its parent again — the tree's
    // bubble-up design (indicator rides the ancestor so the top-level
    // row catches attention) applies once more: the parent row pulses.
    const parentTitle = screen.getByText("Parent");
    const parentRowTitle = parentTitle.closest("button")?.querySelector("span");
    expect(parentRowTitle?.className).toContain("animate-unread-pulse");

    // The pending child stays reachable one click away: its own row
    // renders the pending treatment (the depth-1 row shows the
    // indicator, not the depth-0 pulse class).
    await act(async () => { screen.getByLabelText("Expand subtasks").click(); });
    await screen.findByText("Child with prompt");
    const childRow = screen.getByText("Child with prompt").closest("button")!;
    expect(childRow.querySelector(".text-amber-500,[data-busy]")).toBeTruthy();
  });

  it("pending indicator shows even when session is unread", async () => {
    mockSessionPendingActions = () => new Set(["sess-urgent"]);
    mockIsSessionUnread = (sid: string) => sid === "sess-urgent";
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-urgent", title: "Urgent", messageCount: 2, status: "idle", hasUnread: true },
    ],
      recovering: false,
      unknownFresh: 0,
    });

    renderSidebar();

    await screen.findByText("Urgent");
    const titleSpan = screen.getByText("Urgent");
    expect(titleSpan.className).toContain("animate-unread-pulse");
  });
});
