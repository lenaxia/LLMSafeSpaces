/**
 * #2469: the compaction's EXECUTION indicator — the owner's report:
 * "/compact doesn't work + no indication that compaction is happening".
 * The /compact notice ("Compaction requested — runs when the current
 * turn ends") only ever marked the REQUEST; after that NOTHING in the
 * UI indicated the compaction was executing. agentd now publishes the
 * execution as typed notice parts on the contract stream
 * (compact-start / compact-done / compact-failure — the PublishNotice
 * surface, compact.go's #2469 emission); this file pins the banner's
 * lifecycle against those frames:
 *
 *   compact-start   → the indicator is present  (data-testid="compaction-indicator")
 *   compact-done    → the indicator is cleared
 *   compact-failure → the indicator is cleared AND the failure is
 *                     surfaced on the sessionErrors ⚠️ surface (the
 *                     B2 live failure arm's shape — the typed fact the
 *                     user sees, never a swallowed WARN)
 *
 * The notice parts must NOT confirm session busy (a compaction notice
 * on an idle session is not a turn — the false-busy class), pinned by
 * the non-compact-part arm staying busy-silent and the notice arm
 * early-returning before confirmSessionBusy.
 *
 * Born-red per #2416: pre-fix (no indicator, no gate) every lifecycle
 * assertion here REDs on the main-tree harness — the A/B is recorded
 * in the worklog.
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { screen, waitFor, act } from "@testing-library/react";
import { render } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { ChatPage } from "./ChatPage";
import { TooltipProvider } from "../components/ui";
import { ThemeProvider } from "../providers/ThemeProvider";
import type { Event } from "../abi/llmsafespaces/abi/v1/contract_pb";
import { EventSchema, EventType, PartSchema, PartType } from "../abi/llmsafespaces/abi/v1/contract_pb";
import type { SessionSnapshot } from "../abi/llmsafespaces/abi/v1/abi_pb";

vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getStatus: vi.fn(),
    getSessions: vi.fn().mockResolvedValue([]),
    getSessionsWithTruthState: vi.fn().mockResolvedValue({ sessions: [], recovering: false, unknownFresh: 0 }),
    activate: vi.fn(),
    list: vi.fn().mockResolvedValue({ items: [], pagination: { limit: 20, offset: 0, total: 0 } }),
    listModels: vi.fn().mockResolvedValue({ models: [], currentModel: "" }),
    setModel: vi.fn().mockResolvedValue({ model: "", applied: false }),
    renameWorkspace: vi.fn(),
    renameSession: vi.fn(),
    deleteWorkspace: vi.fn(),
    suspend: vi.fn(),
    abortSession: vi.fn(),
    markSessionSeen: vi.fn().mockResolvedValue(undefined),
    deleteSession: vi.fn().mockResolvedValue(undefined),
  },
}));
vi.mock("../providers/SessionActivityProvider", () => ({
  useIsSessionDeleted: () => false,
  useClearPendingUnread: () => () => {},
  useClearSessionBusy: () => () => {},
  useConfirmSessionBusy: () => () => { busyConfirms++; },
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
  SessionActivityProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  useWhileAwayStalenessSweep: () => {},
}));
vi.mock("../api/messages", () => {
  const gh = vi.fn().mockResolvedValue([]);
  return {
    messagesApi: {
      getHistory: gh,
      getHistoryPage: vi.fn().mockImplementation(async () => {
        const msgs = await gh();
        return { messages: msgs, nextCursor: undefined };
      }),
      sendAsync: vi.fn(),
      queueMessage: vi.fn().mockResolvedValue({ messageID: "msg_q_mock" }),
      getQueue: vi.fn().mockResolvedValue({ messages: [] }),
      deleteQueueMessage: vi.fn().mockResolvedValue(undefined),
    },
  };
});
vi.mock("../api/sessions", () => ({ sessionsApi: { create: vi.fn() } }));

// Platform stream (workspace events only after the cutover) — captured,
// not driven here.
let capturedPlatformHandler: ((data: unknown) => void) | null = null;
vi.mock("../hooks/useEventStream", () => ({
  useEventStream: vi.fn((_workspaceId: string | undefined, handler: (data: unknown) => void) => {
    capturedPlatformHandler = handler;
  }),
}));

// Contract stream: capture the options ChatPage registers; the fold
// state stays empty — the indicator rides the notice-part events, not
// the fold (the fold's inFly clears on IDLE, which precedes the
// boundary compaction on the busy path — the page state is the
// deterministic channel).
let capturedContractOptions: {
  onEvent: (event: Event, seq: bigint) => void;
  onSnapshot: (state: { seq: bigint; sessions: ReadonlyMap<string, SessionSnapshot> }) => void;
  onReconnect: () => void;
} | null = null;
let contractState: { seq: bigint; sessions: Map<string, SessionSnapshot> };
vi.mock("../hooks/useContractStream", () => ({
  useContractStream: vi.fn((_workspaceId: string | undefined, options: Record<string, unknown>) => {
    capturedContractOptions = options as typeof capturedContractOptions;
    return contractState;
  }),
}));

import { workspacesApi } from "../api/workspaces";

// The busy-confirmation counter — the notice arms must never bump it.
let busyConfirms = 0;

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
}

function renderChat(qc: QueryClient, path: string) {
  const wsId = path.split("/")[2];
  const sesId = path.split("/")[3];
  qc.setQueryData(["workspace-status", wsId], { phase: "Active", contextTotal: 200000 });
  qc.setQueryData(["workspaces"], { items: [], pagination: { limit: 20, offset: 0, total: 0 } });
  if (sesId) {
    qc.setQueryData(["messages", wsId, sesId], { pages: [{ messages: [], nextCursor: undefined }], pageParams: [undefined] });
  }
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <ThemeProvider>
          <TooltipProvider delayDuration={0}>
            <Routes>
              <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
            </Routes>
          </TooltipProvider>
        </ThemeProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** A PART_END contract event carrying one agentd compaction notice part. */
function compactionNoticeEvent(sessionId: string, partId: string, text: string): Event {
  return create(EventSchema, {
    type: EventType.PART_END,
    sessionId,
    partId,
    part: create(PartSchema, { id: partId, type: PartType.TEXT, payload: { case: "text", value: text } }),
  } as Parameters<typeof create>[1]);
}

function fireNotice(sessionId: string, partId: string, text: string) {
  act(() => { capturedContractOptions?.onEvent(compactionNoticeEvent(sessionId, partId, text), 1n); });
}

async function renderReady(qc: QueryClient, path = "/chat/ws-1/ses-1") {
  const utils = renderChat(qc, path);
  await waitFor(() => {
    expect(capturedContractOptions).not.toBeNull();
    expect(capturedPlatformHandler).not.toBeNull();
  });
  return utils;
}

// --- Tests ---

describe("#2469 — the compaction execution indicator", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    busyConfirms = 0;
    capturedPlatformHandler = null;
    capturedContractOptions = null;
    contractState = { seq: 0n, sessions: new Map() };
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({
      phase: "Active",
      contextTotal: 200000,
    });
    (workspacesApi.list as ReturnType<typeof vi.fn>).mockResolvedValue({
      items: [{ id: "ws-1", name: "WS", phase: "Active" }],
      pagination: { limit: 20, offset: 0, total: 1 },
    });
    (workspacesApi.getSessionsWithTruthState as ReturnType<typeof vi.fn>).mockResolvedValue({ sessions: [], recovering: false, unknownFresh: 0 });
  });

  it("compact-start → the indicator is present (the compaction's happening rendered)", async () => {
    const qc = makeQC();
    await renderReady(qc);
    expect(screen.queryByTestId("compaction-indicator")).not.toBeInTheDocument();
    fireNotice("ses-1", "compact-start", "Compacting session history…");
    await waitFor(() => {
      expect(screen.getByTestId("compaction-indicator")).toBeInTheDocument();
    });
    expect(screen.getByText("Compacting session history…")).toBeInTheDocument();
  });

  it("compact-done → the indicator is cleared (the completion's clearance)", async () => {
    const qc = makeQC();
    await renderReady(qc);
    fireNotice("ses-1", "compact-start", "Compacting session history…");
    await waitFor(() => {
      expect(screen.getByTestId("compaction-indicator")).toBeInTheDocument();
    });
    fireNotice("ses-1", "compact-done", "Session history compacted.");
    await waitFor(() => {
      expect(screen.queryByTestId("compaction-indicator")).not.toBeInTheDocument();
    });
  });

  it("compact-failure → the indicator is cleared AND the failure is surfaced (never a swallowed WARN)", async () => {
    const qc = makeQC();
    await renderReady(qc);
    fireNotice("ses-1", "compact-start", "Compacting session history…");
    await waitFor(() => {
      expect(screen.getByTestId("compaction-indicator")).toBeInTheDocument();
    });
    fireNotice("ses-1", "compact-failure", "⚠️ Compaction failed: summarize failed: 500 upstream");
    await waitFor(() => {
      expect(screen.queryByTestId("compaction-indicator")).not.toBeInTheDocument();
    });
    // The typed failure fact the user sees — the sessionErrors ⚠️ surface.
    await waitFor(() => {
      expect(screen.getByText(/Compaction failed: summarize failed: 500 upstream/)).toBeInTheDocument();
    });
  });

  it("notice parts never confirm session busy — a compaction notice is not a turn", async () => {
    const qc = makeQC();
    await renderReady(qc);
    fireNotice("ses-1", "compact-start", "Compacting session history…");
    fireNotice("ses-1", "compact-done", "Session history compacted.");
    fireNotice("ses-1", "compact-failure", "⚠️ Compaction failed: x");
    expect(busyConfirms).toBe(0);
  });

  it("an ordinary PART_END does not drive the indicator (the id gate is exact)", async () => {
    const qc = makeQC();
    await renderReady(qc);
    fireNotice("ses-1", "part-plain", "just some streamed text");
    expect(screen.queryByTestId("compaction-indicator")).not.toBeInTheDocument();
    expect(busyConfirms).toBeGreaterThan(0);
  });
});
