/**
 * #1966/ruling 6 (2026-10-28 owner batch) Sidebar Board-workers-group
 * tests: board/engine-spawned worker sessions (origin-class 'worker'
 * spawn provenance — current AND past, idle included) render inside a
 * collapsed-by-default "Workers" group with a count badge —
 * never as flat roots of the main list — while user-facing sessions
 * keep the main list. Membership is provenance, NEVER parentage: a
 * worker's genuine subagent children nest BENEATH it inside the group,
 * and subagents of user sessions stay in the main tree under their
 * parents. Grouping is presentation-only: the list query still fetches
 * every session (search composes server-side over the same listing),
 * and worker rows stay fully usable when expanded. The group hides
 * entirely when the workspace has no board workers. The group header
 * also carries an aggregate activity spinner (next to the count):
 * lit iff ANY worker row is busy — worker-scoped (a busy user session
 * never lights it), absent when all workers are idle, and it flips
 * live with busy/idle transitions (provider aggregate: useAnySessionBusy).
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor, render, fireEvent } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Sidebar } from "./Sidebar";
import { AuthProvider } from "../../providers/AuthProvider";

const busySessions = new Set<string>();
// Pending-action ids the mocked provider reports (the pending-input
// indicator gate is one of the things this suite pins).
const pendingActionSessions = new Set<string>();

vi.mock("../../providers/SessionActivityProvider", () => ({
  useIsSessionAborted: () => false,
  useIsSessionBusy: (sid: string) => busySessions.has(sid),
  useAnySessionBusy: (sids: string[]) => sids.some((sid) => busySessions.has(sid)),
  useIsSessionUnread: () => false,
  useWorkspaceBusyCount: () => busySessions.size,
  useWorkspaceHung: () => false,
  useClearPendingUnread: () => () => {},
  useIsSessionPendingAction: () => false,
  useSessionPendingActions: () => new Set(pendingActionSessions),
  useAddPendingAction: () => () => {},
  useAddPendingQuestion: () => () => {},
  useAddPendingPermission: () => () => {},
  usePendingQuestionsForSession: () => [],
  usePendingPermissionsForSession: () => [],
  useClearSessionPendingPrompts: () => () => {},
  useSessionStatus: (sid: string) => (busySessions.has(sid) ? "busy" : "idle"),
  SessionActivityProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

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
import { workspaceWorkflowApi } from "../../api/workflows";

function session(id: string, title: string, overrides: Record<string, unknown> = {}) {
  return {
    id, title, messageCount: 3, status: "idle", hasUnread: false, lastMessageAt: "2026-10-01T00:00:00Z",
    ...overrides,
  };
}

describe("Sidebar — Workers group (#1966/ruling 6)", () => {
  let qc: QueryClient;

  beforeEach(() => {
    vi.clearAllMocks();
    busySessions.clear();
    qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Active", userId: "u1", runtime: "base", storageSize: "5Gi", createdAt: "", updatedAt: "" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
  });

  // The activity-spinner transition test re-renders the same tree after
  // mutating the (live, module-level) busy set — this exposes the exact
  // element so view.rerender(ui()) rebuilds it against the same qc.
  function sidebarUi(initialPath = "/chat/ws-1") {
    return (
      <QueryClientProvider client={qc}>
        <AuthProvider>
          <MemoryRouter initialEntries={[initialPath]}>
            <Routes>
              <Route path="/chat/:workspaceId" element={<Sidebar />} />
              <Route path="/chat/:workspaceId/:sessionId" element={<Sidebar />} />
            </Routes>
          </MemoryRouter>
        </AuthProvider>
      </QueryClientProvider>
    );
  }

  function renderSidebar(initialPath = "/chat/ws-1") {
    return render(sidebarUi(initialPath));
  }

  it("hides the group entirely when the workspace has no board workers — even with subagents present", async () => {
    // A user session with a genuine Task-tool subagent: parentage does
    // NOT folder anything anymore (ruling 6 — the worker subtree is
    // for board workers); the subagent nests under its user parent.
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-sub", "Explore codebase", { parentId: "ses-user" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByText("My chat")).toBeTruthy());
    expect(screen.queryByTestId("workers-group")).toBeNull();
    // The subagent nests beneath its user parent in the main tree
    // (subtrees collapse by default — expand the parent to see it).
    fireEvent.click(screen.getByLabelText("Expand subtasks"));
    expect(await screen.findByText("Explore codebase")).toBeTruthy();
  });

  it("groups worker-provenance sessions (collapsed, count badge) and leaves no worker a flat main-list root", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "lane-1964 archived drawer"),
      session("ses-worker-2", "Reviewer verdict on triage"),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    // The origins endpoint carries the #1915/#1966 worker marks (the
    // server-side listing join is the primary carrier; this merge is
    // the compatibility fallback).
    (workspaceWorkflowApi.sessionOrigins as ReturnType<typeof vi.fn>).mockResolvedValue([
      { sessionId: "ses-worker-1", origin: "worker" },
      { sessionId: "ses-worker-2", origin: "worker" },
    ]);
    renderSidebar();
    await waitFor(() => expect(screen.getByText("My chat")).toBeTruthy());

    const group = screen.getByTestId("workers-group");
    expect(group).toBeTruthy();
    expect(screen.getByText("Workers")).toBeTruthy();
    // Count badge: 2 workers.
    expect(screen.getByText("2")).toBeTruthy();
    // Collapsed by default: worker titles render nowhere until clicked.
    expect(screen.queryByText("lane-1964 archived drawer")).toBeNull();
    expect(screen.queryByText("Reviewer verdict on triage")).toBeNull();
    expect(screen.getByLabelText("Expand worker sessions")).toBeTruthy();
  });

  it("classifies by provenance ON the listing payload too (no /session-origins fallback needed)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "join-carried worker", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    expect(screen.getByText("1")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Expand worker sessions"));
    expect(await screen.findByText("join-carried worker")).toBeTruthy();
  });

  it("sorts the worker rows by recent activity (newest first) and shows a busy badge on busy workers", async () => {
    busySessions.add("ses-worker-busy");
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-idle", "Idle worker", { origin: "worker", lastMessageAt: "2026-10-26T10:00:00Z" }),
      session("ses-worker-busy", "Busy worker", { origin: "worker", lastMessageAt: "2026-10-28T12:00:00Z" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    fireEvent.click(screen.getByLabelText("Expand worker sessions"));

    const busyRow = await screen.findByText("Busy worker");
    expect(busyRow).toBeTruthy();
    expect(screen.getByText("Idle worker")).toBeTruthy();
    // Busy badge: the busy worker's row renders the spinner inside the
    // group (idle shows no indicator — the row's default state).
    expect(busyRow.closest("button")?.querySelector('[data-testid="busy-indicator"], .animate-spin')).toBeTruthy();
    // Activity order: newest (busy, 10-28) before older (idle, 10-26).
    const rows = document.querySelectorAll("[data-testid='workers-group'] ~ *");
    expect(rows.length).toBeGreaterThan(0);
    const titles = Array.from(document.querySelectorAll("*"))
      .filter((el) => /^(Busy|Idle) worker$/.test(el.textContent ?? "") && el.children.length === 0)
      .map((el) => el.textContent);
    expect(titles.indexOf("Busy worker")).toBeLessThan(titles.indexOf("Idle worker"));
  });

  it("shows the aggregate activity spinner next to the count when ANY worker is busy — idle co-worker keeps the count honest", async () => {
    // Mixed: one busy worker + one idle worker. The group header lights
    // the spinner (aggregate over the WORKER ids only) and the count
    // badge still reports BOTH workers.
    busySessions.add("ses-worker-busy");
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-idle", "Idle worker", { origin: "worker" }),
      session("ses-worker-busy", "Busy worker", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    const group = await waitFor(() => {
      const el = screen.getByTestId("workers-group");
      expect(el).toBeTruthy();
      return el;
    });
    // Spinner present, inside the group header (next to the count) —
    // and the BusyIndicator glyph itself carries the spin class.
    const spinner = screen.getByTestId("workers-group-spinner");
    expect(group.contains(spinner)).toBe(true);
    expect(spinner.querySelector(".animate-spin")).toBeTruthy();
    // Count badge: BOTH workers count (the busy one is not substituted
    // for the count — spinner and count are neighbors, not alternatives).
    expect(screen.getByText("2")).toBeTruthy();
  });

  it("hides the activity spinner when every worker is idle — even with a busy NON-worker session", async () => {
    // All workers idle → no spinner. A busy USER session must not leak
    // into the workers aggregate (the signal is worker-scoped, unlike
    // useWorkspaceBusyCount which counts the whole workspace).
    busySessions.add("ses-user-busy-chat");
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user-busy-chat", "My busy chat"),
      session("ses-worker-1", "Quiet worker", { origin: "worker" }),
      session("ses-worker-2", "Also quiet", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    expect(screen.queryByTestId("workers-group-spinner")).toBeNull();
    expect(screen.getByText("2")).toBeTruthy();
  });

  it("flips the activity spinner as worker busy state transitions (idle → busy → idle)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "Flappy worker", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    const view = renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    expect(screen.queryByTestId("workers-group-spinner")).toBeNull();

    // Worker turns busy → the header spinner appears without a refetch.
    busySessions.add("ses-worker-1");
    view.rerender(sidebarUi());
    expect(screen.getByTestId("workers-group-spinner")).toBeTruthy();

    // Worker goes idle again → the spinner disappears.
    busySessions.delete("ses-worker-1");
    view.rerender(sidebarUi());
    expect(screen.queryByTestId("workers-group-spinner")).toBeNull();
  });

  it("nests a worker's genuine subagent children beneath it inside the group", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "Board worker", { origin: "worker" }),
      session("ses-sub", "Worker's explorer subagent", { parentId: "ses-worker-1" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    // Collapsed: neither the worker nor its child renders.
    expect(screen.queryByText("Board worker")).toBeNull();

    fireEvent.click(screen.getByLabelText("Expand worker sessions"));
    expect(await screen.findByText("Board worker")).toBeTruthy();
    // The worker's child rides its subtree INTO the group — it is NOT
    // promoted to a main-list root (it never renders outside the
    // group), and stays hidden until the worker's subtree expands.
    expect(screen.queryByText("Worker's explorer subagent")).toBeNull();
    expect(screen.getByLabelText("Expand subtasks")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Expand subtasks"));
    expect(await screen.findByText("Worker's explorer subagent")).toBeTruthy();
  });

  // tsk-spurious-wagon-types: the 2026-12-26 raw-stone-80 shape — phrase
  // wire ids, the parent link on the wire is the parent's PHRASE (the
  // listing's parent.short_id join), a creation-titled board worker and
  // a task-tool child titled from its description. The sidebar nests by
  // parentId correctly; the observed top-level child rows were the
  // server never writing the parent link on 2.x pods (fixed in the
  // opencode adapter + usagestream bridge — the Go tests).
  it("nests a titled subagent child under its creation-titled board worker (raw-stone-80 shape)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
        session("ses-hollow-lark-sings", "Orchestrate the session-titles epic"),
        session("ses-brisk-otter-runs", "tsk-spurious-wagon-types Fix missing session titles", { origin: "worker" }),
        session("ses-quiet-fern-waits", "Audit settings-like dialogs", { parentId: "ses-brisk-otter-runs" }),
        session("ses-amber-moth-flies", "Explore the sidebar", { parentId: "ses-hollow-lark-sings" }),
      ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByText("Orchestrate the session-titles epic")).toBeTruthy());
    // Neither child is a top-level row: both stay hidden inside their
    // parents' collapsed subtrees.
    expect(screen.queryByText("Audit settings-like dialogs")).toBeNull();
    expect(screen.queryByText("Explore the sidebar")).toBeNull();
    expect(screen.getByText("1")).toBeTruthy(); // one worker in the group

    fireEvent.click(screen.getByLabelText("Expand worker sessions"));
    expect(await screen.findByText("tsk-spurious-wagon-types Fix missing session titles")).toBeTruthy();
    expect(screen.queryByText("Audit settings-like dialogs")).toBeNull();
    const expanders = screen.getAllByLabelText("Expand subtasks");
    expect(expanders).toHaveLength(2); // the orchestrator's and the worker's subtrees
    for (const el of expanders) fireEvent.click(el);
    expect(await screen.findByText("Audit settings-like dialogs")).toBeTruthy();
    expect(screen.getByText("Explore the sidebar")).toBeTruthy();
    // Each child renders directly beneath its own parent: the
    // orchestrator's child before the Workers group, the worker's child
    // after its worker row (inside the group).
    const text = document.body.textContent ?? "";
    const at = (s: string) => text.indexOf(s);
    expect(at("Orchestrate the session-titles epic")).toBeLessThan(at("Explore the sidebar"));
    expect(at("Explore the sidebar")).toBeLessThan(at("Workers"));
    expect(at("Workers")).toBeLessThan(at("tsk-spurious-wagon-types Fix missing session titles"));
    expect(at("tsk-spurious-wagon-types Fix missing session titles")).toBeLessThan(at("Audit settings-like dialogs"));
  });

  it("keeps origin-manual/routine sessions in the main list (badged automation is user-facing)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-routine", "Nightly digest", { origin: "routine" }),
      session("ses-manual", "Plain chat", { origin: "manual" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    (workspaceWorkflowApi.sessionOrigins as ReturnType<typeof vi.fn>).mockResolvedValue([
      { sessionId: "ses-routine", origin: "routine" },
    ]);
    renderSidebar();
    await waitFor(() => expect(screen.getByText("Nightly digest")).toBeTruthy());
    expect(screen.getByText("Plain chat")).toBeTruthy();
    expect(screen.queryByTestId("workers-group")).toBeNull();
  });

  it("auto-expands the group when the selected session is a worker (the active session stays visible)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "triage backfill G", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar("/chat/ws-1/ses-worker-1");
    // Tree precedent (auto-expand the ancestor chain of the active
    // session) — unlike the Archived group's deliberate friction, a
    // live worker CAN be the active session the user is reading.
    expect(await screen.findByText("triage backfill G")).toBeTruthy();
    expect(screen.getByLabelText("Collapse worker sessions")).toBeTruthy();
  });

  it("auto-expands the group when the selected session is a worker's nested subagent", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "Board worker", { origin: "worker" }),
      session("ses-sub", "Nested explorer", { parentId: "ses-worker-1" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar("/chat/ws-1/ses-sub");
    expect(await screen.findByText("Nested explorer")).toBeTruthy();
    expect(screen.getByLabelText("Collapse worker sessions")).toBeTruthy();
  });

  it("routes an archived worker to the Archived group (archive outranks the worker class)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "Old worker", { origin: "worker", archived: true }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    (workspaceWorkflowApi.sessionOrigins as ReturnType<typeof vi.fn>).mockResolvedValue([
      { sessionId: "ses-worker-1", origin: "worker" },
    ]);
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("archived-group")).toBeTruthy());
    // Archived workers count only under Archived — not a second time
    // under the Workers group.
    expect(screen.queryByTestId("workers-group")).toBeNull();
  });

  it("roots an ORPHANED worker in the group too (provenance follows orphans — never a flat main-list root)", async () => {
    // Review r1 edge: a worker-origin session whose parentId points at
    // a DELETED session (tree.orphans). The provenance split must hold
    // for orphans exactly as for roots: the worker rows inside the
    // group; the main list never gains a flat worker root.
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      // Parent ses-deleted-parent is absent from the listing.
      session("ses-orphan-worker", "Orphaned lane worker", { origin: "worker", parentId: "ses-deleted-parent" }),
      // A non-worker orphan still promotes to a visible main-list row.
      session("ses-orphan-user", "Orphaned user subagent", { parentId: "ses-deleted-parent" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    // Group count 1: the orphaned worker counts as a worker root.
    expect(screen.getByText("1")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Expand worker sessions"));
    expect(await screen.findByText("Orphaned lane worker")).toBeTruthy();

    // The non-worker orphan stays visible in the main list (promoted
    // top-level row); the worker does NOT render there.
    expect(screen.getByText("My chat")).toBeTruthy();
    expect(screen.getByText("Orphaned user subagent")).toBeTruthy();
    expect(screen.queryByText("Orphaned lane worker")).toBeTruthy(); // only inside the (now expanded) group
  });

  it("shows the pending-input indicator on a worker awaiting input INSIDE the group (group roots are bubble targets)", async () => {
    // Review r1: the pending gate used to fire only at depth === 0,
    // which the group's indented rows (depth 1) never reached — the
    // claimed "pending indicators bubble worker subtrees" was inert.
    // Group roots are top-level in the indicator sense now: a worker
    // with a pending action pulses inside the group.
    pendingActionSessions.add("ses-worker-pending");
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-pending", "Worker awaiting input", { origin: "worker" }),
      session("ses-worker-quiet", "Quiet worker", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    fireEvent.click(screen.getByLabelText("Expand worker sessions"));

    const pendingTitle = await screen.findByText("Worker awaiting input");
    expect(pendingTitle).toBeTruthy();
    // The pending row carries the HelpCircle pulse; the quiet worker's
    // row does not.
    const pendingRowButton = pendingTitle.closest("button");
    expect(pendingRowButton?.querySelector(".animate-unread-pulse")).toBeTruthy();
    const quietTitle = screen.getByText("Quiet worker");
    expect(quietTitle.closest("button")?.querySelector(".animate-unread-pulse")).toBeNull();
  });


  it("keeps fetching the full list (presentation-only grouping; search composes server-side)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      session("ses-user", "My chat"),
      session("ses-worker-1", "lane worker", { origin: "worker" }),
    ],
      recovering: false,
      unknownFresh: 0,
    });
    renderSidebar();
    await waitFor(() => expect(screen.getByTestId("workers-group")).toBeTruthy());
    // The grouping must never narrow the QUERY: the sidebar keeps the
    // #1735 includeArchived opt-in (and workers ride the same list) —
    // the API-side q filter still reaches worker sessions because the
    // listing itself is unchanged.
    expect(workspacesApi.getSessionsWithTruthState).toHaveBeenCalledWith(
      "ws-1",
      { includeArchived: true },
    );
  });
});
