import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, screen, waitFor, act } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ChatPage } from "./ChatPage";
import { TooltipProvider } from "../components/ui";
import { ApiClientError } from "../api/client";

// Issue #2446 — the workspace-readiness-aware selection flow.
//
// Pin A (the lost-selection shape → apply-on-ready): the session
// selection's history query can 503 into the exact
// {"error":"workspace not ready","phase","retryAfter"} body
// (proxy_adapter_crosscutting.go:59) through the stale-cache race (the
// cached "Active" renders before the status refetch lands) or the
// Active-pod-lag window (the phase says Active, the pod is not serving
// yet). Pre-fix the ONLY feedback was the post-failure
// ChatHistoryErrorBanner and NOTHING applied the stored selection when
// the workspace became ready — the user's action stayed stranded on the
// banner until a manual Retry. The fix consumes the 503's own
// retryAfter hint: the selection applies itself on the API's cadence.
//
// Pin B (the missing-indicator shape): the readiness panel covered ONLY
// the four transitioning phases (Pending/Creating/Resuming/Suspending —
// ChatPage's isTransitioning set). A workspace in "Failed" (or
// Terminating/Terminated) rendered NOTHING pre-emptively: the selection
// surface showed a live composer over a dead pod, and the phase only
// became visible after a selection failed. The fix renders the API's
// own `phase` vocabulary pre-emptively for EVERY not-ready phase.
//
// Both pins were born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run).

vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getStatus: vi.fn().mockResolvedValue({ phase: "Active", sessions: [] }),
    activate: vi.fn(),
    list: vi.fn().mockResolvedValue({ items: [], pagination: { limit: 20, offset: 0, total: 0 } }),
    listModels: vi.fn().mockResolvedValue({ models: [], currentModel: "" }),
    setModel: vi.fn().mockResolvedValue({ model: "", applied: false }),
    renameWorkspace: vi.fn().mockResolvedValue({}),
    renameSession: vi.fn().mockResolvedValue({}),
    abortSession: vi.fn(),
    getSession: vi.fn().mockResolvedValue({ title: "" }),
    markSessionSeen: vi.fn().mockResolvedValue(undefined),
    getSessions: vi.fn().mockResolvedValue([]),
    ensureSession: vi.fn().mockResolvedValue({ sessionId: "sess-new", workspaceId: "ws-1" }),
  },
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
const getHistoryPageMock = vi.fn();
vi.mock("../api/messages", () => ({
  messagesApi: {
    getHistory: vi.fn().mockResolvedValue([]),
    getHistoryPage: (workspaceId: string, sessionId: string, opts: unknown) =>
      getHistoryPageMock(workspaceId, sessionId, opts),
    sendAsync: vi.fn(),
    queueMessage: vi.fn().mockResolvedValue({ messageID: "msg_q_mock" }),
    getQueue: vi.fn().mockResolvedValue({ messages: [] }),
  },
}));
vi.mock("../api/sessions", () => ({ sessionsApi: { create: vi.fn() } }));
vi.mock("../hooks/useEventStream", () => ({ useEventStream: vi.fn() }));

import { workspacesApi } from "../api/workspaces";

type Mock = ReturnType<typeof vi.fn>;

function makeChatUi() {
  return (
    <MemoryRouter initialEntries={["/chat/ws-1/sess-1"]}>
      <TooltipProvider delayDuration={0}>
        <Routes>
          <Route path="/chat/:workspaceId" element={<ChatPage />} />
          <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>
  );
}

function renderChat() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  const view = render(<QueryClientProvider client={qc}>{makeChatUi()}</QueryClientProvider>);
  return { qc, rerender: () => view.rerender(<QueryClientProvider client={qc}>{makeChatUi()}</QueryClientProvider>) };
}

beforeEach(() => {
  vi.clearAllMocks();
  getHistoryPageMock.mockReset();
  getHistoryPageMock.mockResolvedValue({ messages: [], nextCursor: undefined });
});

afterEach(() => {
  vi.useRealTimers();
});

describe("ChatPage — readiness-aware session selection (#2446)", () => {
  it("pin A (lost-selection → apply-on-ready): a history 503 (workspace not ready) surfaces the phase AND self-heals on the API's own retryAfter — the stored selection applies without a manual Retry", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    // The stale-cache race: the status renders the cached "Active" while
    // the workspace pod is actually resuming — the history fires into
    // the boot window and 503s with the API's readiness body.
    (workspacesApi.getStatus as Mock).mockResolvedValue({ phase: "Active", sessions: [] });
    getHistoryPageMock
      .mockRejectedValueOnce(
        new ApiClientError(503, {
          error: "workspace not ready",
          phase: "Resuming",
          retryAfter: 10,
        } as unknown as ConstructorParameters<typeof ApiClientError>[1]),
      )
      .mockResolvedValue({ messages: [], nextCursor: undefined });
    renderChat();

    await waitFor(() => {
      expect(getHistoryPageMock).toHaveBeenCalledTimes(1);
    });

    // The post-failure arm renders the phase — the missing-indicator
    // shape at the banner (pre-fix the 503's phase/retryAfter were
    // discarded; the banner read only `reason`).
    const bannerPhase = await screen.findByTestId("workspace-readiness-phase");
    expect(bannerPhase).toHaveTextContent("Resuming");

    // Pre-fix NOTHING applied the stored selection when the workspace
    // became ready — the banner stranded until a manual Retry. The fix
    // consumes the 503's own retryAfter and refetches on that cadence.
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    await waitFor(
      () => {
        expect(getHistoryPageMock).toHaveBeenCalledTimes(2);
      },
      { timeout: 5000 },
    );
    // The retry succeeded — the stranded state cleared.
    await waitFor(() => {
      expect(screen.queryByText(/workspace not ready/i)).not.toBeInTheDocument();
    });
  });

  it("pin A (regression guard): the phase-gated store-and-apply — NO doomed history request while the status reads not-ready; the selection applies on ready", async () => {
    // The gate pre-dates this fix (activeWorkspaceId = isReady ? …),
    // pinned here so the store-and-apply shape cannot regress.
    (workspacesApi.getStatus as Mock).mockResolvedValue({ phase: "Resuming" });
    const { qc } = renderChat();

    await waitFor(() => {
      expect(workspacesApi.getStatus).toHaveBeenCalled();
    });
    expect(getHistoryPageMock).not.toHaveBeenCalled();

    // The workspace becomes ready — the production update path is the
    // user SSE stream's workspace.phase event invalidating
    // ["workspace-status", id] (useUserEventStream.ts). Simulate it.
    (workspacesApi.getStatus as Mock).mockResolvedValue({ phase: "Active", sessions: [] });
    await qc.refetchQueries({ queryKey: ["workspace-status", "ws-1"] });

    await waitFor(
      () => {
        expect(getHistoryPageMock).toHaveBeenCalledWith("ws-1", "sess-1", expect.anything());
      },
      { timeout: 3000 },
    );
  });

  it("pin B (missing-indicator): the phase renders pre-emptively for EVERY not-ready phase — Failed included — where the selection happens", async () => {
    (workspacesApi.getStatus as Mock).mockResolvedValue({
      phase: "Failed",
      message: "pod crash-looping",
    });
    renderChat();

    // Pre-fix "Failed" was in NO phase set: no panel, no phase text —
    // the selection surface showed a live composer over a dead pod.
    // findByTestId waits for the status read to land (the panel itself
    // appears immediately with phase undefined).
    const indicator = await screen.findByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Failed");
    expect(indicator).toHaveTextContent("Failed");
    expect(screen.getByTestId("workspace-readiness-panel")).toBeInTheDocument();
    // The controller's own state text rides along.
    await waitFor(() => {
      expect(screen.getByTestId("transitioning-status-message")).toHaveTextContent(/pod crash-looping/);
    });
  });

  it("pin B (transitioning vocabulary): Resuming renders the phase verbatim, pre-emptively", async () => {
    (workspacesApi.getStatus as Mock).mockResolvedValue({ phase: "Resuming" });
    renderChat();

    const indicator = await screen.findByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Resuming");
    expect(indicator).toHaveTextContent("Resuming");
  });

  it("ready: no readiness panel, the selection surface is live", async () => {
    (workspacesApi.getStatus as Mock).mockResolvedValue({ phase: "Active", sessions: [] });
    renderChat();

    await waitFor(() => {
      expect(getHistoryPageMock).toHaveBeenCalled();
    });
    expect(screen.queryByTestId("workspace-readiness-panel")).not.toBeInTheDocument();
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();
  });
});
