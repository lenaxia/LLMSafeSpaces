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
import { MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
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
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stale"));
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/already finished/i);
    // A 409 is never retried unconditionally on its own (0081 §3A) —
    // stopping whatever runs now is offered as Force stop.
    expect(workspacesApi.abortSession).toHaveBeenCalledTimes(1);
    (workspacesApi.abortSession as ReturnType<typeof vi.fn>).mockResolvedValue(undefined);
    fireEvent.click(screen.getByRole("button", { name: "Force stop" }));
    // Force stop is the real force (tsk-ember-pelican-supports): on pi it
    // kills the session's agent process at once.
    await waitFor(() => expect(workspacesApi.abortSession).toHaveBeenLastCalledWith("ws-1", "sess-1", { force: true }));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));
  });
});

// tsk-basic-abbey-rambles: every Stop outcome is visible — the incident's
// eight 502s were swallowed and the Stop button looked dead.
describe("composer Stop outcomes (tsk-basic-abbey-rambles)", () => {
  const abort = () => workspacesApi.abortSession as ReturnType<typeof vi.fn>;
  const bad502 = () => new ApiClientError(502, { error: "failed to abort session" } as never);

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

  it("a success shows 'Stopped'", async () => {
    abort().mockResolvedValue(undefined);
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/^Stopped\./);
  });

  it("a latched answer shows the latched state", async () => {
    abort().mockResolvedValue({ latched: true });
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "latched"));
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/stopped as soon as it begins/i);
  });

  it("a conditional 502 falls back to one unconditional stop", async () => {
    abort().mockRejectedValueOnce(bad502()).mockResolvedValueOnce(undefined);
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));
    expect(abort().mock.calls).toEqual([
      ["ws-1", "sess-1", { ifTurnSeq: 7 }],
      ["ws-1", "sess-1", undefined],
    ]);
  });

  it("a 502 that persists shows an error with a visible retry", async () => {
    abort().mockRejectedValue(bad502());
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "retryable"));
    const banner = screen.getByTestId("stop-outcome");
    expect(banner).toHaveAttribute("role", "alert");
    expect(banner.textContent).toMatch(/didn't go through/i);
    expect(banner.textContent).toMatch(/failed to abort session/);
    expect(abort()).toHaveBeenCalledTimes(2); // conditional + the one unconditional fallback

    // Retry is visible and re-issues the stop.
    abort().mockReset();
    abort().mockResolvedValue(undefined);
    fireEvent.click(screen.getByRole("button", { name: "Retry stop" }));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));
    expect(abort()).toHaveBeenCalledWith("ws-1", "sess-1", { ifTurnSeq: 7 });
  });

  it("a transport failure is retryable too", async () => {
    abort().mockRejectedValue(new TypeError("Failed to fetch"));
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "retryable"));
    expect(screen.getByRole("button", { name: "Retry stop" })).toBeInTheDocument();
  });

  it("a stop that killed the agent process says so (tsk-ember-pelican-supports)", async () => {
    abort().mockResolvedValue({ outcome: "killed", detail: "the agent process did not stop in time, so it was killed and restarted; the session's history is kept" });
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "killed"));
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/agent process was restarted/i);
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/history is kept/i);
  });

  it("a non-retryable refusal shows the error and offers Force stop for a conditional stop", async () => {
    abort().mockRejectedValue(new ApiClientError(400, { error: "invalid abort body" } as never));
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "error"));
    expect(screen.getByTestId("stop-outcome").textContent).toMatch(/invalid abort body/);
    expect(abort()).toHaveBeenCalledTimes(1);
    abort().mockResolvedValue(undefined);
    fireEvent.click(screen.getByRole("button", { name: "Force stop" }));
    await waitFor(() => expect(abort()).toHaveBeenLastCalledWith("ws-1", "sess-1", { force: true }));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));
  });

  // The stopSeqRef guard: a late answer to an older Stop never overwrites
  // the newer outcome, and never leaks into the next session.
  function deferred<T>() {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  }

  it("a late answer to an older Stop never overwrites the newer outcome", async () => {
    const first = deferred<undefined>();
    abort().mockReturnValueOnce(first.promise).mockResolvedValueOnce(undefined);
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn")); // stop #1 — in flight
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopping"));
    fireEvent.click(screen.getByTestId("stop-btn")); // stop #2 — lands first
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped"));

    // Stop #1's 502 arrives late: no banner flip, and no unconditional
    // fallback fired on its behalf.
    await act(async () => { first.reject(bad502()); await Promise.resolve(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
    expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopped");
    expect(abort()).toHaveBeenCalledTimes(2);
  });

  it("a Stop still in flight at a session switch never surfaces in the next session", async () => {
    const first = deferred<undefined>();
    abort().mockReturnValueOnce(first.promise);
    let goTo: (path: string) => void = () => {};
    function NavProbe() {
      const navigate = useNavigate();
      goTo = navigate;
      return null;
    }
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <MemoryRouter initialEntries={["/chat/ws-1/sess-1"]}>
          <TooltipProvider delayDuration={0}>
            <NavProbe />
            <Routes>
              <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
            </Routes>
          </TooltipProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(capturedContractOptions).not.toBeNull());
    applySnapshot(1n, [makeSessionSnapshot("sess-1", { status: SessionStatus.BUSY, turnSeq: 7n })]);
    sendContractEvent(textPartEnd("p-ev", "streaming", "sess-1"));
    await waitFor(() => expect(screen.getByTestId("stop-btn")).toBeInTheDocument());
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toHaveAttribute("data-outcome", "stopping"));

    act(() => goTo("/chat/ws-1/sess-2"));
    await waitFor(() => expect(screen.queryByTestId("stop-outcome")).not.toBeInTheDocument());

    // Session 1's stop fails after the switch: nothing renders in session 2,
    // and no fallback stop is fired.
    await act(async () => { first.reject(bad502()); await Promise.resolve(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
    expect(screen.queryByTestId("stop-outcome")).not.toBeInTheDocument();
    expect(abort()).toHaveBeenCalledTimes(1);
  });

  it("Dismiss clears the outcome", async () => {
    abort().mockRejectedValue(bad502());
    await renderBusy(7n);
    fireEvent.click(screen.getByTestId("stop-btn"));
    await waitFor(() => expect(screen.getByTestId("stop-outcome")).toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: "Dismiss" })).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByTestId("stop-outcome")).not.toBeInTheDocument();
  });
});
