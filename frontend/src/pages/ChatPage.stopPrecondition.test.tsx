/**
 * Design 0081 §3A: the composer Stop carries the turn this view shows in
 * flight; the server stops only THAT turn and answers 409 stale_turn when
 * it already ended — rendered as a notice, never as a stop of the next
 * turn. Harness: the ChatPage.reconnect.test mocks, with ChatView's Stop
 * exposed.
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, waitFor, act, screen, fireEvent } from "@testing-library/react";
import { ApiClientError } from "../api/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ChatPage } from "./ChatPage";
import { TooltipProvider } from "../components/ui";
import { create } from "@bufbuild/protobuf";
import {
  EventSchema,
  PartSchema,
  EventType,
  PartType,
  SessionStatus,
} from "../abi/llmsafespaces/abi/v1/contract_pb";
import type { Event } from "../abi/llmsafespaces/abi/v1/contract_pb";
import type { SessionSnapshot } from "../abi/llmsafespaces/abi/v1/abi_pb";
import { SessionSnapshotSchema } from "../abi/llmsafespaces/abi/v1/abi_pb";

// --- Mocks (mirroring ChatPage.sse.test.tsx, the reference pattern) ---

// Provider prompt store so the pendingPromptCount guard reflects prompts
// delivered outside the fold (set directly by tests; read at render time
// by the usePendingQuestionsForSession mock).
const promptStore = vi.hoisted(() => ({ questions: [] as Array<Record<string, unknown>> }));

vi.mock("../providers/SessionActivityProvider", () => ({
  useIsSessionDeleted: () => false,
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
  usePendingQuestionsForSession: () => promptStore.questions,
  usePendingPermissionsForSession: () => [],
  useClearSessionPendingPrompts: () => () => {},
  useWorkspaceInputSnapshot: () => undefined,
  SessionActivityProvider: ({ children }: { children: any }) => <>{children}</>,
  useWhileAwayStalenessSweep: () => {},
}));

vi.mock("../api/workspaces", () => ({
  workspacesApi: {
    getStatus: vi.fn(),
    activate: vi.fn(),
    list: vi.fn().mockResolvedValue({ items: [], pagination: { limit: 20, offset: 0, total: 0 } }),
    renameWorkspace: vi.fn().mockResolvedValue(undefined),
    renameSession: vi.fn().mockResolvedValue(undefined),
    markSessionSeen: vi.fn().mockResolvedValue(undefined),
    getSessions: vi.fn().mockResolvedValue([]),
    abortSession: vi.fn().mockResolvedValue(undefined),
  },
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

// Platform stream — mocked inert; it carries platform events only (no
// session state) after the cutover.
vi.mock("../hooks/useEventStream", () => ({
  useEventStream: vi.fn(),
}));

// Contract stream — captured options + controllable fold state.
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

vi.mock("../components/chat/ChatView", () => ({
  ChatView: (props: Record<string, unknown>) => {
    return (
      <div
        data-testid="chat-view"
        data-stream-parts={JSON.stringify(props.streamParts ?? [])}
        data-streaming={String(props.streaming ?? false)}
        data-messages={JSON.stringify(props.messages ?? [])}
      >
        <button data-testid="stop-btn" onClick={() => (props.onAbort as () => void)()}>stop</button>
        <textarea
          disabled={props.disabled as boolean}
          onChange={() => {}}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              (props.onSend as (t: string) => void)((e.target as HTMLTextAreaElement).value);
            }
          }}
        />
      </div>
    );
  },
}));

import { workspacesApi } from "../api/workspaces";
import { messagesApi } from "../api/messages";

// --- Helpers ---

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0 } },
  });
}

function renderChat(qc: QueryClient, path: string) {
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[path]}>
        <TooltipProvider delayDuration={0}>
          <Routes>
            <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
          </Routes>
        </TooltipProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function sendContractEvent(evt: Event, seq: bigint = 1n) {
  act(() => { capturedContractOptions?.onEvent(evt, seq); });
}

function applySnapshot(atSeq: bigint, sessions: SessionSnapshot[]) {
  contractState = { seq: atSeq, sessions: new Map(sessions.map((s) => [s.sessionId, s])) };
  act(() => { capturedContractOptions?.onSnapshot(contractState); });
}

function textPartEnd(partId: string, text: string, sessionId: string): Event {
  return create(EventSchema, {
    sessionId,
    type: EventType.PART_END,
    partId,
    part: create(PartSchema, { id: partId, type: PartType.TEXT, payload: { case: "text", value: text } }),
  } as Parameters<typeof create>[1]);
}

function makeSessionSnapshot(sessionId: string, init: Record<string, unknown> = {}): SessionSnapshot {
  return create(SessionSnapshotSchema, { sessionId, ...init } as Parameters<typeof create>[1]);
}

// --- Tests ---

describe("composer Stop carries the turn precondition (design 0081 §3A)", () => {
  beforeEach(() => {
    capturedContractOptions = null;
    contractState = { seq: 0n, sessions: new Map() };
    promptStore.questions = [];
    vi.clearAllMocks();
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({ phase: "Active" });
    (messagesApi.getHistory as ReturnType<typeof vi.fn>).mockResolvedValue([]);
  });

  async function renderBusy(turnSeq: bigint) {
    renderChat(makeQueryClient(), "/chat/ws-1/sess-1");
    await waitFor(() => expect(capturedContractOptions).not.toBeNull());
    applySnapshot(1n, [makeSessionSnapshot("sess-1", { status: SessionStatus.BUSY, turnSeq })]);
    sendContractEvent(textPartEnd("p-ev", "streaming", "sess-1"));
    await waitFor(() => expect(screen.getByTestId("stop-btn")).toBeInTheDocument());
  }

  it("sends ifTurnSeq from the fold's view of the in-flight turn", async () => {
    (workspacesApi.abortSession as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(workspacesApi.abortSession).toHaveBeenCalledWith("ws-1", "sess-1", { ifTurnSeq: 7 }));
  });

  it("a 409 stale_turn renders the already-finished notice", async () => {
    (workspacesApi.abortSession as ReturnType<typeof vi.fn>).mockRejectedValue(
      new ApiClientError(409, { error: "the turn this stop targeted is no longer in flight", code: "stale_turn" } as never),
    );
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-stale-notice")).toBeInTheDocument());
    expect(screen.getByTestId("stop-stale-notice").textContent).toMatch(/already finished/i);
  });
});
