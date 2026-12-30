/**
 * The client never auto-aborts a session (design 0081 §3A). The former
 * fold-driven stuck-session auto-abort decided "stuck" from cached
 * history + a BUSY fold + empty pendingInputs + a 1.5s dwell — exactly
 * the state right after a user answers a question — and killed the live
 * turn (2026-12-27 rational-abbey-wiggles incident). These pins hold the
 * removal: every former trigger shape leaves the turn alone. Stuck-on-
 * lost-input recovery is agentd's, behind a revision-guarded check.
 *
 * All session state is driven through the mocked useContractStream: the
 * module-level `contractState` provides the viewed session's fold, and
 * `applySnapshot(...)` invokes the captured onSnapshot callback.
 */
import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, waitFor, act, screen } from "@testing-library/react";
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

function busyFold(sessionId: string, pendingInputs: Array<Record<string, unknown>> = []): SessionSnapshot {
  return makeSessionSnapshot(sessionId, { status: SessionStatus.BUSY, pendingInputs });
}

/** Stuck-tool history fixture (old-suite shape): the last assistant
 * message ends with a question/permission tool_use part still "running". */
function stuckHistory(toolText: string): Array<Record<string, unknown>> {
  return [
    { id: "msg-user", role: "user", parts: [{ type: "text", text: "push to github" }] },
    {
      id: "msg-asst",
      role: "assistant",
      parts: [{ type: "tool_use", text: toolText, toolState: "running" }],
    },
  ];
}

const STUCK_QUESTION = "question: GitHub auth required";
const STUCK_PERMISSION = "permission: shell";

function getRenderedMessages(): Array<{ id: string; role: string; parts: Array<{ type: string; text?: string }> }> {
  const el = screen.getByTestId("chat-view");
  return JSON.parse(el.getAttribute("data-messages") || "[]");
}

function abortMock() {
  return workspacesApi.abortSession as ReturnType<typeof vi.fn>;
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

// --- Tests ---

describe("No client auto-abort of sessions that look stuck on an input tool", () => {
  beforeEach(() => {
    capturedContractOptions = null;
    contractState = { seq: 0n, sessions: new Map() };
    promptStore.questions = [];
    vi.clearAllMocks();
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({ phase: "Active" });
    abortMock().mockResolvedValue(undefined);
  });

  async function renderStuck(qc: QueryClient, sessionId: string, history: Array<Record<string, unknown>>) {
    (messagesApi.getHistory as ReturnType<typeof vi.fn>).mockResolvedValue(history);
    renderChat(qc, `/chat/ws-1/${sessionId}`);
    await waitFor(() => expect(capturedContractOptions).not.toBeNull());
    // Deterministic: the stuck tool is rendered from history (history
    // loaded → the abort effect has run once with an empty fold).
    await waitFor(
      () => expect(getRenderedMessages().some((m) => m.parts.some((p) => p.type === "tool_use"))).toBe(true),
      { timeout: 5000 },
    );
  }

  /** Completes the evidence: a fold snapshot (BUSY, no pendingInputs)
   * stamped after mount, plus a live part event to force the re-render
   * that re-reads the mutated contractState (the mocked hook is a plain
   * vi.fn — only a ChatPage re-render picks up the new fold). */
  function armEvidence(sessionId: string, fold?: SessionSnapshot) {
    applySnapshot(1n, [fold ?? busyFold(sessionId)]);
    sendContractEvent(textPartEnd("p-ev", "streaming", sessionId));
  }

  // Design 0081 §3A (2026-12-27 rational-abbey-wiggles incident): the
  // client never decides a session is stuck. Every shape the former
  // client auto-abort fired on — including the just-answered question
  // whose cached history still reads "running" — must leave the live
  // turn alone. Each of these reddens against the auto-abort effect.
  it("stuck-looking question tool + BUSY fold + no pendingInputs + fresh snapshot → NO client abort, no interrupted banner", async () => {
    const qc = makeQueryClient();
    await renderStuck(qc, "sess-stuck", stuckHistory(STUCK_QUESTION));

    armEvidence("sess-stuck");

    // Well past the former 1500ms dwell.
    await sleep(2800);
    expect(abortMock()).not.toHaveBeenCalled();
    expect(screen.queryByText(/session was interrupted/i)).toBeNull();
  }, 10000);

  it("stuck-looking permission tool → NO client abort", async () => {
    const qc = makeQueryClient();
    await renderStuck(qc, "sess-perm", stuckHistory(STUCK_PERMISSION));

    armEvidence("sess-perm");

    await sleep(2800);
    expect(abortMock()).not.toHaveBeenCalled();
    expect(screen.queryByText(/session was interrupted/i)).toBeNull();
  }, 10000);

  it("the incident shape: a just-answered question (cached history still running, server says completed) → NO client abort", async () => {
    const qc = makeQueryClient();
    await renderStuck(qc, "sess-answered", stuckHistory(STUCK_QUESTION));
    // The user answered: opencode completed the tool and the turn resumed,
    // but this page's cached history has not refetched yet.
    (messagesApi.getHistory as ReturnType<typeof vi.fn>).mockResolvedValue([
      { id: "msg-user", role: "user", parts: [{ type: "text", text: "push to github" }] },
      { id: "msg-asst", role: "assistant", parts: [{ type: "tool_use", text: STUCK_QUESTION, toolState: "completed" }] },
    ]);

    armEvidence("sess-answered");

    await sleep(2800);
    expect(abortMock()).not.toHaveBeenCalled();
    expect(screen.queryByText(/session was interrupted/i)).toBeNull();
  }, 10000);

});

describe("Contract-stream reconnect reconciliation", () => {
  beforeEach(() => {
    capturedContractOptions = null;
    contractState = { seq: 0n, sessions: new Map() };
    promptStore.questions = [];
    vi.clearAllMocks();
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({ phase: "Active" });
    (messagesApi.getHistory as ReturnType<typeof vi.fn>).mockResolvedValue([]);
    (messagesApi.getHistoryPage as ReturnType<typeof vi.fn>).mockImplementation(async () => {
      const msgs = await (messagesApi.getHistory as ReturnType<typeof vi.fn>)();
      return { messages: msgs, nextCursor: undefined };
    });
  });

  it("contract-stream reconnect refreshes the queue and refetches message history (issue 440 — transcript resync)", async () => {
    const qc = makeQueryClient();
    renderChat(qc, "/chat/ws-1/sess-1");
    await waitFor(() => expect(capturedContractOptions).not.toBeNull());
    await waitFor(() => expect(screen.getByTestId("chat-view")).toBeInTheDocument());

    const historyBefore = (messagesApi.getHistoryPage as ReturnType<typeof vi.fn>).mock.calls.length;
    const queueBefore = (messagesApi.getQueue as ReturnType<typeof vi.fn>).mock.calls.length;

    act(() => { capturedContractOptions?.onReconnect(); });

    // A stream gap may have missed persisted messages — the reconnect
    // path must resync the transcript and the queue.
    await waitFor(() => {
      expect((messagesApi.getHistoryPage as ReturnType<typeof vi.fn>).mock.calls.length).toBeGreaterThan(historyBefore);
      expect((messagesApi.getQueue as ReturnType<typeof vi.fn>).mock.calls.length).toBeGreaterThan(queueBefore);
    });
  });
});
