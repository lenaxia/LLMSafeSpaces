import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import { render } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ChatPage } from "./ChatPage";
import { TooltipProvider } from "../components/ui";

vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getStatus: vi.fn(),
    activate: vi.fn(),
    list: vi.fn(),
    getSession: vi.fn().mockResolvedValue({ title: "" }),
    renameWorkspace: vi.fn().mockResolvedValue({}),
    deleteWorkspace: vi.fn().mockResolvedValue({}),
    suspend: vi.fn().mockResolvedValue({}),
    getSessions: vi.fn().mockResolvedValue([]),
    getSessionsWithTruthState: vi.fn().mockResolvedValue({ sessions: [], recovering: false, unknownFresh: 0 }),
    markSessionSeen: vi.fn().mockResolvedValue(undefined),
    ensureSession: vi.fn(),
    renameSession: vi.fn().mockResolvedValue(undefined),
    abortSession: vi.fn(),
    deleteSession: vi.fn().mockResolvedValue({}),
    listModels: vi.fn().mockResolvedValue({ models: [], currentModel: "" }),
    setModel: vi.fn().mockResolvedValue({ model: "", applied: false }),
  },
}));
vi.mock("../api/messages", () => {
  const gh = vi.fn().mockResolvedValue([]);
  return { messagesApi: { getHistory: gh, getHistoryPage: vi.fn().mockImplementation(async () => { const msgs = await gh(); return { messages: msgs, nextCursor: undefined }; }), sendAsync: vi.fn(), queueMessage: vi.fn().mockResolvedValue({ messageID: "msg_q_mock" }), getQueue: vi.fn().mockResolvedValue({ messages: [] }), deleteQueueMessage: vi.fn().mockResolvedValue(undefined) } };
});
vi.mock("../api/sessions", () => ({ sessionsApi: { create: vi.fn() } }));
vi.mock("../hooks/useEventStream", () => ({ useEventStream: vi.fn() }));
vi.mock("../hooks/useUserEventStream", () => ({ useUserEventStream: vi.fn() }));
vi.mock("../hooks/useChatStream", () => ({
  useChatStream: vi.fn(() => ({
    send: vi.fn(),
    abort: vi.fn(),
    streaming: false,
    localStreaming: false,
    notifySessionIdle: vi.fn(),
    error: null,
    clearError: vi.fn(),
    atCapRetryAfter: null,
    clearAtCap: vi.fn(),
    streamTimedOut: false,
    clearStreamTimedOut: vi.fn(),
  })),
}));
vi.mock("../providers/SessionActivityProvider", () => ({
  useIsSessionDeleted: () => false,
  useWhileAwayStalenessSweep: () => {},
  useClearPendingUnread: () => () => {},
  useClearSessionBusy: () => () => {},
  useConfirmSessionBusy: () => () => {},
  useIsSessionBusy: () => false,
  useIsSessionUnread: () => false,
  useWorkspaceBusyCount: () => 0,
    useWorkspaceHung: () => false,
  useIsSessionPendingAction: () => false,
  useSessionPendingActions: () => new Set<string>(),
  useAddPendingAction: () => () => {},
  useRemovePendingAction: () => () => {},
  useDropPendingAction: () => () => {},
  useAddPendingQuestion: () => () => {},
  useAddPendingPermission: () => () => {},
  usePendingQuestionsForSession: () => [],
  usePendingPermissionsForSession: () => [],
  useClearSessionPendingPrompts: () => () => {},
    useWorkspaceInputSnapshot: () => undefined,
  SessionActivityProvider: ({ children }: { children: any }) => <>{children}</>,
}));

import { workspacesApi } from "../api/workspaces";

function renderChat(path: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return {
    qc,
    ...render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[path]}>
          <TooltipProvider delayDuration={0}>
            <Routes>
              <Route path="/chat/:workspaceId" element={<ChatPage />} />
              <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
            </Routes>
          </TooltipProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    ),
  };
}

describe("ChatPage — archived sessions are read-only (#1627)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({ phase: "Active" });
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "My Workspace", phase: "Active" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
  });

  it("hides the composer and shows the archived banner (history stays viewable)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-old", archived: true, title: "Old work", messageCount: 5, status: "idle", hasUnread: false },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    renderChat("/chat/ws-1/sess-old");

    await waitFor(() => {
      expect(screen.getByRole("status")).toBeInTheDocument();
    });
    expect(screen.getByText(/archived and read-only/i)).toBeInTheDocument();
    expect(screen.getByText(/Unarchive it/i)).toBeInTheDocument();
    expect(screen.queryByPlaceholderText("Type a message...")).not.toBeInTheDocument();

    // #1735: the sessions query feeds the shared sidebar cache (and its
    // Archived group) — the opted-in fetch is load-bearing here too.
    expect(workspacesApi.getSessionsWithTruthState).toHaveBeenCalledWith(
      "ws-1",
      { includeArchived: true },
    );
  });

  it("keeps the composer for a live session (archived absent)", async () => {
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessions: [
      { id: "sess-live", title: "Live work", messageCount: 1, status: "idle", hasUnread: false },
      ],
      recovering: false,
      unknownFresh: 0,
    });

    renderChat("/chat/ws-1/sess-live");

    await waitFor(() => {
      expect(screen.getByPlaceholderText("Type a message...")).toBeInTheDocument();
    });
    expect(screen.queryByText(/archived and read-only/i)).not.toBeInTheDocument();
  });
});
