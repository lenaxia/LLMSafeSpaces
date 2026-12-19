import { describe, beforeEach, afterEach, expect, it, vi } from "vitest";
import { act, screen, waitFor } from "@testing-library/react";
import { render as rtlRender } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { render } from "../../test/utils";
import { MessagePart } from "./MessagePart";
import { MessageBubble } from "./MessageBubble";
import { transformHistory } from "../../api/messages";
import { ChatPage } from "../../pages/ChatPage";
import { TooltipProvider } from "../ui";
import type { Event } from "../../abi/llmsafespaces/abi/v1/contract_pb";
import { EventSchema, PartSchema } from "../../abi/llmsafespaces/abi/v1/contract_pb";
import type { SessionSnapshot } from "../../abi/llmsafespaces/abi/v1/abi_pb";
import { SessionSnapshotSchema } from "../../abi/llmsafespaces/abi/v1/abi_pb";
import { workspacesApi } from "../../api/workspaces";

// B7 — lifecycle-edge recovery, the L4 render arm (docs/
// harness-behavior-contract.md §2.9): "an orphaned in-flight tool part
// renders HONESTLY ABORTED (`harness restart` — the UI renders the fold;
// the agent's next turn knows the tool died)".
//
// The fold's two arrivals, both pinned here:
//   1. LIVE — the generation-change orphan sweep publishes a synthetic
//      PART_END carrying TOOL_STATUS_ERROR + the reason "harness restart"
//      (cmd/workspace-agentd/sessionstate/authority.go
//      captureOrphanedPartsLocked, OrphanSweepReason). The streaming
//      bubble must flip ⟳ running → ✗ aborted with the reason visible.
//   2. HISTORY — the adapter's transcript repair closes already-orphaned
//      parts at read time with the same reason (pkg/agent/opencode/
//      adapter.go repairOrphanedRunningTools). The transcript must render
//      the ✗ aborted card, never an eternal spinner.
//
// The component-level render was ALREADY honest pre-pin (the 2026-11-12
// error-block family) — these arms are GREEN regression pins by
// construction: they exist to redden the day a drift makes an orphaned
// tool render as a live spinner again.

// Env mock mirrors MessagePart.toolErrors.test.tsx (DevPreviewOutput's
// env import chain — the component module imports getEnv unconditionally).
vi.mock("../../env", () => ({
  getEnv: () => ({ apiBaseUrl: "/api/v1", turnstileSiteKey: "" }),
  loadEnv: async () => ({ apiBaseUrl: "/api/v1", turnstileSiteKey: "" }),
}));

vi.mock("../../lib/shiki", () => ({
  highlight: vi.fn().mockResolvedValue(null),
}));

describe("B7 render arm — the orphaned tool part renders HONESTLY ABORTED (component)", () => {
  let consoleSpy: ReturnType<typeof vi.spyOn>;
  beforeEach(() => {
    consoleSpy = vi.spyOn(console, "error").mockImplementation(() => {});
  });
  afterEach(() => {
    consoleSpy.mockRestore();
  });

  it("the synthetic fold state (error + 'harness restart') renders ✗ with the reason visible WITHOUT expanding anything", () => {
    render(
      <MessagePart
        part={{
          type: "tool_use",
          name: "bash",
          toolState: "error",
          toolError: "harness restart",
          input: { command: "sleep 600" },
        }}
        isUser={false}
      />,
    );
    // The honest abort: the ✗ card...
    expect(screen.getByText(/✗ bash/)).toBeInTheDocument();
    // ...and the fold's reason visible WITHOUT opening any <details>
    // (the 1eee7f28 precedent: content behind the collapsed pane
    // effectively does not exist).
    const err = screen.getByTestId("tool-error");
    expect(err).toBeVisible();
    expect(screen.getByText(/harness restart/)).toBeVisible();
  });

  it("the fold is NOT a live spinner: a running-state tool renders ⟳ (the pre-fold live state), the folded one does not", () => {
    // The contrast arm — before the fold lands, the RUNNING part is
    // honest (the tool was live when the harness died). The fold must
    // REPLACE it, not coexist with it.
    render(
      <MessagePart
        part={{ type: "tool_use", name: "bash", toolState: "running", toolError: undefined }}
        isUser={false}
      />,
    );
    expect(screen.getByText(/⟳ bash/)).toBeInTheDocument();
    expect(screen.queryByTestId("tool-error")).not.toBeInTheDocument();
  });
});

describe("B7 render arm — the transcript chain (transformHistory → render)", () => {
  it("the repaired history shape (state error + 'harness restart') renders the honest abort in the transcript", () => {
    // The wire shape repairOrphanedRunningTools serves: ToolState
    // {status: error, error: "harness restart"} on the tool part.
    const messages = transformHistory([
      { id: "msg_u1", type: "user", parts: [{ type: "text", text: "run the long tool" }] },
      {
        id: "msg_orphan",
        type: "assistant",
        parts: [
          {
            type: "tool",
            id: "prt_orphan",
            tool: {
              name: "bash",
              callId: "call_orphan",
              input: { command: "sleep 600" },
              state: { status: "error", error: "harness restart" },
            },
          },
        ],
      },
    ]);
    const orphan = messages.find((m) => m.id === "msg_orphan")!;
    const part = orphan.parts.find((p) => p.type === "tool_use")!;
    expect(part.toolState).toBe("error");
    expect(part.toolError).toBe("harness restart");
    render(<MessageBubble message={orphan} />);
    expect(screen.getByText(/✗ bash/)).toBeInTheDocument();
    expect(screen.getByTestId("tool-error")).toBeVisible();
    expect(screen.getByText(/harness restart/)).toBeVisible();
    // The eternal-spinner shape must not render: no ⟳ anywhere.
    expect(screen.queryByText(/⟳/)).not.toBeInTheDocument();
  });
});

// --- The live fold (the generation-change orphan sweep's render half) ---
//
// The sweep's synthetic PART_END rides the contract stream; ChatPage's
// part handler must flip the in-flight streaming bubble from running to
// the honest abort. Harness mirrors ChatPage.sse.test.tsx's pattern
// (the captured contract-stream options + the probe ChatView).

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    getStatus: vi.fn(),
    activate: vi.fn(),
    list: vi.fn().mockResolvedValue({ items: [], pagination: { limit: 20, offset: 0, total: 0 } }),
    markSessionSeen: vi.fn().mockResolvedValue(undefined),
    getSessions: vi.fn().mockResolvedValue([]),
    abortSession: vi.fn().mockResolvedValue(undefined),
  },
}));
vi.mock("../../providers/SessionActivityProvider", () => ({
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
  SessionActivityProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));
vi.mock("../../api/messages", async (importOriginal) => {
  // Partial mock: the ChatPage harness needs the mocked messagesApi;
  // the transcript-chain pins need the REAL transformHistory.
  const actual = await importOriginal<typeof import("../../api/messages")>();
  const gh = vi.fn().mockResolvedValue([]);
  return {
    ...actual,
    messagesApi: { getHistory: gh, getHistoryPage: vi.fn().mockImplementation(async () => { const msgs = await gh(); return { messages: msgs, nextCursor: undefined }; }), sendAsync: vi.fn(), queueMessage: vi.fn().mockResolvedValue({ messageID: "msg_q_mock" }), getQueue: vi.fn().mockResolvedValue({ messages: [] }), deleteQueueMessage: vi.fn().mockResolvedValue(undefined) },
  };
});
vi.mock("../../api/sessions", () => ({ sessionsApi: { create: vi.fn() } }));

let capturedContractOptions: {
  onEvent: (event: Event, seq: bigint) => void;
  onSnapshot: (state: { seq: bigint; sessions: ReadonlyMap<string, SessionSnapshot> }) => void;
  onReconnect: () => void;
} | null = null;
let contractState: { seq: bigint; sessions: Map<string, SessionSnapshot> };
vi.mock("../../hooks/useEventStream", () => ({
  useEventStream: vi.fn((_workspaceId: string | undefined, _handler: (data: unknown) => void) => {}),
}));
vi.mock("../../hooks/useContractStream", () => ({
  useContractStream: vi.fn((_workspaceId: string | undefined, options: Record<string, unknown>) => {
    capturedContractOptions = options as typeof capturedContractOptions;
    return contractState;
  }),
}));

const mockComposerValue = { current: "" };
vi.mock("../../components/chat/ChatView", () => ({
  ChatView: (props: Record<string, unknown>) => (
    <div
      data-testid="chat-view"
      data-stream-parts={JSON.stringify(props.streamParts ?? [])}
      data-streaming={String(props.streaming ?? false)}
    >
      <textarea
        disabled={props.disabled as boolean}
        onChange={(e) => { mockComposerValue.current = (e.target as HTMLTextAreaElement).value; }}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.shiftKey) {
            e.preventDefault();
            (props.onSend as (t: string) => void)(mockComposerValue.current);
          }
        }}
      />
    </div>
  ),
}));

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0 } },
  });
}

function sendContractEvent(evt: Event, seq: bigint = 1n) {
  act(() => { capturedContractOptions?.onEvent(evt, seq); });
}

function applySnapshot(atSeq: bigint, sessions: SessionSnapshot[]) {
  contractState = { seq: atSeq, sessions: new Map(sessions.map((s) => [s.sessionId, s])) };
  act(() => { capturedContractOptions?.onSnapshot(contractState); });
}

function getStreamParts(): Array<{ type: string; text: string; toolState?: string; toolCallID?: string; toolError?: string }> {
  const el = screen.getByTestId("chat-view");
  return JSON.parse(el.getAttribute("data-stream-parts") || "[]");
}

function toolPartEvent(type: number, partId: string, tool: { name: string; callId?: string; status?: number; error?: string }, messageId?: string): Event {
  return create(EventSchema, {
    type,
    sessionId: "sess-1",
    messageId,
    partId,
    part: create(PartSchema, {
      id: partId,
      type: 3, // PART_TOOL
      payload: {
        case: "tool",
        value: {
          callId: tool.callId ?? "",
          name: tool.name,
          ...(tool.status !== undefined || tool.error !== undefined
            ? { state: { ...(tool.status !== undefined ? { status: tool.status } : {}), ...(tool.error !== undefined ? { error: tool.error } : {}) } }
            : {}),
        },
      },
    }),
  } as Parameters<typeof create>[1]);
}

function makeSessionSnapshot(sessionId: string, init: Record<string, unknown> = {}): SessionSnapshot {
  return create(SessionSnapshotSchema, { sessionId, ...init } as Parameters<typeof create>[1]);
}

describe("B7 render arm — the live fold flips the in-flight tool bubble (ChatPage)", () => {
  beforeEach(() => {
    capturedContractOptions = null;
    contractState = { seq: 0n, sessions: new Map() };
    vi.clearAllMocks();
    (workspacesApi.getStatus as ReturnType<typeof vi.fn>).mockResolvedValue({ phase: "Active" });
  });

  it("the orphan sweep's synthetic PART_END (error + 'harness restart') replaces the running tool's ⟳ — the honest abort renders", async () => {
    // The sweep's shape: the part was in-flight (PART_START running)
    // when the harness generation changed; the sweep folds it with
    // TOOL_STATUS_ERROR (4) + OrphanSweepReason, same tool call id.
    const qc = makeQueryClient();
    rtlRender(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={["/chat/ws-1/sess-1"]}>
          <TooltipProvider delayDuration={0}>
            <Routes>
              <Route path="/chat/:workspaceId/:sessionId" element={<ChatPage />} />
            </Routes>
          </TooltipProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(capturedContractOptions).not.toBeNull());
    applySnapshot(1n, [makeSessionSnapshot("sess-1", { status: 3 })]); // BUSY: the turn is live

    // The tool goes in-flight mid-turn.
    sendContractEvent(toolPartEvent(5, "prt_run", { name: "bash", callId: "call_1", status: 2 }, "msg_1"), 2n);
    await waitFor(() => expect(getStreamParts()).toHaveLength(1));
    expect(getStreamParts()[0]).toMatchObject({ toolState: "running", toolCallID: "call_1" });

    // The generation changes: the sweep publishes the synthetic PART_END
    // (the clone keeps the call id; the state is the honest abort).
    sendContractEvent(toolPartEvent(7, "prt_run", { name: "bash", callId: "call_1", status: 4, error: "harness restart" }, "msg_1"), 3n);
    await waitFor(() => expect(getStreamParts()[0]?.toolState).toBe("error"));
    const folded = getStreamParts()[0]!;
    expect(folded.toolError).toBe("harness restart");
    expect(folded.toolCallID).toBe("call_1");
    // Exactly one bubble — the fold REPLACED the running state, it did
    // not spawn a second part.
    expect(getStreamParts()).toHaveLength(1);
  });
});
