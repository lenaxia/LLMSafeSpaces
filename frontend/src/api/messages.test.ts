import { describe, expect, it, vi } from "vitest";
import { transformHistory } from "./messages";
import { messagesApi } from "./messages";
import fixtures245 from "./history-2-4-5-tool-parts.fixture.json";

describe("transformHistory", () => {
  it("extracts createdAt from contract message (ISO string)", () => {
    const iso = "2026-08-10T12:00:00.000Z";
    const raw = [
      {
        id: "msg_1",
        type: "user",
        createdAt: iso,
        parts: [{ type: "text", text: "hello" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.createdAt).toEqual(iso);
  });

  it("extracts modelID from model.id on assistant messages", () => {
    const raw = [
      {
        id: "msg_2",
        type: "assistant",
        createdAt: "2026-08-10T12:00:00.000Z",
        model: { id: "gpt-4o", provider: "openai" },
        parts: [{ type: "text", text: "hi there" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.modelID).toBe("gpt-4o");
  });

  it("omits modelID on user messages", () => {
    const raw = [
      {
        id: "msg_1",
        type: "user",
        createdAt: "2026-08-10T12:00:00.000Z",
        parts: [{ type: "text", text: "hello" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result[0]!.modelID).toBeUndefined();
  });

  it("omits createdAt when absent", () => {
    const raw = [
      {
        id: "msg_1",
        type: "user",
        parts: [{ type: "text", text: "hello" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result[0]!.createdAt).toBeUndefined();
  });

  it("omits modelID when model is absent", () => {
    const raw = [
      {
        id: "msg_2",
        type: "assistant",
        createdAt: "2026-08-10T12:00:00.000Z",
        parts: [{ type: "text", text: "response" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result[0]!.modelID).toBeUndefined();
  });

  it("handles reasoning parts", () => {
    const raw = [
      {
        id: "msg_1",
        type: "assistant",
        createdAt: "2026-08-10T12:00:00.000Z",
        model: { id: "claude-3.5-sonnet" },
        parts: [{ type: "reasoning", reasoning: "step by step" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts[0]).toEqual({ type: "reasoning", text: "step by step" });
  });

  it("handles tool parts from contract shape", () => {
    const raw = [
      {
        id: "msg_1",
        type: "assistant",
        parts: [{
          type: "tool",
          tool: {
            name: "bash",
            input: { command: "ls -la" },
            output: "file.go",
            state: { status: "completed" },
          },
        }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts[0]!.type).toBe("tool_use");
    expect(result[0]!.parts[0]!.text).toBe("bash");
    expect(result[0]!.parts[0]!.toolState).toBe("completed");
    expect(result[0]!.parts[0]!.input).toEqual({ command: "ls -la" });
    expect(result[0]!.parts[0]!.toolOutput).toBe("file.go");
  });

  it("preserves part id and tool callId — the reconnect boundary gate keys on them", () => {
    // ChatPage.historyPartIds (US-15.4) matches live SSE part.updated
    // events against history part identities. Dropping them makes the
    // gate a no-op and duplicates in-flight parts after an SSE reconnect.
    const raw = [
      {
        id: "msg_1",
        type: "assistant",
        parts: [{
          type: "tool",
          id: "prt_running",
          tool: {
            name: "bash",
            callId: "call_running",
            input: { command: "ls -la" },
            output: "file.go",
            state: { status: "running" },
          },
        }],
      },
    ];
    const result = transformHistory(raw);
    const part = result[0]!.parts[0]!;
    expect(part.id).toBe("prt_running");
    expect(part.toolCallId).toBe("call_running");
  });

  it("handles file_change parts", () => {
    const raw = [
      {
        id: "msg_1",
        type: "assistant",
        parts: [{
          type: "file_change",
          fileChange: { path: "foo.go", patch: "diff", status: "modified" },
        }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts[0]!.type).toBe("file_change");
  });

  it("handles multiple messages with mixed metadata", () => {
    const raw = [
      {
        id: "msg_1",
        type: "user",
        createdAt: "2026-08-10T12:00:00.000Z",
        parts: [{ type: "text", text: "hi" }],
      },
      {
        id: "msg_2",
        type: "assistant",
        createdAt: "2026-08-10T12:00:05.000Z",
        model: { id: "gpt-4o" },
        parts: [{ type: "text", text: "hello" }],
      },
      {
        id: "msg_3",
        type: "user",
        parts: [{ type: "text", text: "bye" }],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(3);
    expect(result[0]!.createdAt).toBe("2026-08-10T12:00:00.000Z");
    expect(result[0]!.modelID).toBeUndefined();
    expect(result[1]!.createdAt).toBe("2026-08-10T12:00:05.000Z");
    expect(result[1]!.modelID).toBe("gpt-4o");
    expect(result[2]!.createdAt).toBeUndefined();
    expect(result[2]!.modelID).toBeUndefined();
  });

  it("filters out messages with no displayable parts", () => {
    const raw = [
      {
        id: "msg_1",
        type: "assistant",
        parts: [{ type: "file_change", fileChange: {} }], // has parts but... wait, file_change IS displayable
      },
      {
        id: "msg_3",
        type: "user",
        parts: [], // user messages with no displayable parts drop
      },
    ];
    const result = transformHistory(raw);
    // msg_1 has file_change part (displayable); msg_3 (user, no parts) drops.
    expect(result).toHaveLength(1);
    expect(result[0]!.id).toBe("msg_1");
  });

  // B2 (contract §2.9): a zero-part assistant turn NEVER renders as a
  // normal completion — the 2026-12-13 IC-1 class at the render seam.
  // The translation keeps the turn and marks it with the canonical
  // zero-part failure (mirroring pkg/session.AttachTurnFailure's output)
  // when the wire carried no envelope. This pin REPLACES the old
  // silent-drop expectation: dropping the turn was the silent-gap shape
  // (four completed-empty turns, the diagnosis only in sidecar logs).
  it("keeps a zero-part assistant turn as a marked failed turn (never a clean completion)", () => {
    const raw = [
      {
        id: "msg_zero",
        type: "assistant",
        parts: [],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.id).toBe("msg_zero");
    expect(result[0]!.error).toEqual({
      code: "empty_completion", // design 0081 §3B
      message: "generation produced no content (empty assistant turn)",
    });
  });

  // B2: the wire's own envelope rides VERBATIM — never overwritten, and
  // the abort marker (code "aborted") is preserved as aborted.
  it("threads the turn-failure envelope verbatim (aborted stays aborted)", () => {
    const raw = [
      {
        id: "msg_abort",
        type: "assistant",
        parts: [],
        error: { code: "aborted", message: "assistant turn aborted" },
      },
      {
        id: "msg_prov",
        type: "assistant",
        parts: [{ type: "text", text: "partial content" }],
        error: { code: "provider_error", message: '429 "No deployments available"' },
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(2);
    expect(result[0]!.error).toEqual({ code: "aborted", message: "assistant turn aborted" });
    expect(result[1]!.error).toEqual({ code: "provider_error", message: '429 "No deployments available"' });
    expect(result[1]!.parts).toEqual([{ type: "text", text: "partial content" }]);
  });

  // B5 (contract §2.9): the compaction record renders as a TYPED
  // history record — the translation keeps it (never a silent gap) as a
  // typed compaction part carrying the record's summary.
  it("keeps a compaction record as a typed compaction part (both wire shapes)", () => {
    const walked2x = transformHistory([
      {
        id: "msg_c1",
        type: "compaction",
        createdAt: "2026-12-18T09:00:00.000Z",
        parts: [{ type: "text", text: "## Objective\n\nThe turn folded." }],
      },
    ]);
    expect(walked2x).toHaveLength(1);
    expect(walked2x[0]!.parts).toEqual([{ type: "compaction", text: "## Objective\n\nThe turn folded." }]);
    // The V1 CompactionMessage shape: message-level text, no parts.
    const v1 = transformHistory([
      { id: "msg_c2", type: "compaction", text: "summary of the earlier turns" },
    ]);
    expect(v1).toHaveLength(1);
    expect(v1[0]!.parts).toEqual([{ type: "compaction", text: "summary of the earlier turns" }]);
    // A summary-less record still renders as the typed record — never a
    // silent gap (the IC-5 invisible-record shape).
    const bare = transformHistory([{ id: "msg_c3", type: "compaction" }]);
    expect(bare).toHaveLength(1);
    expect(bare[0]!.parts).toEqual([{ type: "compaction", text: "" }]);
  });
});

// Design 0050 D5 (#896): the elapsed badge's start time must survive
// history transformation — deleting the threading line in messages.ts
// fails these tests (review round 1: the line had zero coverage).
describe("transformHistory tool start time (#892 D5)", () => {
  it("threads state.startedAt (legacy ≤1.15.x ISO shape) to toolStartedAt", () => {
    const iso = "2026-08-15T21:35:25.000Z";
    const raw = [
      {
        id: "msg_t1",
        type: "assistant",
        createdAt: "2026-08-15T21:35:00.000Z",
        parts: [
          {
            type: "tool",
            tool: { name: "bash", state: { status: "running", startedAt: iso } },
          },
        ],
      },
    ];
    const result = transformHistory(raw as Parameters<typeof transformHistory>[0]);
    const part = result[0]!.parts[0]!;
    expect(part.type).toBe("tool_use");
    expect(part.toolStartedAt).toEqual(iso);
  });

  it("omits toolStartedAt when the tool state has none (older API payloads)", () => {
    const raw = [
      {
        id: "msg_t2",
        type: "assistant",
        createdAt: "2026-08-15T21:35:00.000Z",
        parts: [{ type: "tool", tool: { name: "bash", state: { status: "running" } } }],
      },
    ];
    const result = transformHistory(raw as Parameters<typeof transformHistory>[0]);
    expect(result[0]!.parts[0]!.toolStartedAt).toBeUndefined();
  });
});

// Owner report 2026-11-12 (tsk-copper-archer-rushes): the runtime sends
// ToolState.error on the history wire; the transcript must surface it.
// Deleting the threading line in messages.ts fails these tests.
describe("transformHistory tool error threading (tsk-copper-archer-rushes)", () => {
  it("threads state.error to toolError on error-state tool parts", () => {
    const raw = [
      {
        id: "msg_e1",
        type: "assistant",
        parts: [{
          type: "tool",
          tool: {
            name: "llmsafespaces_board_import_plan",
            input: { projectId: "prj-1" },
            state: { status: "error", error: "HTTP 409 epic_state: epic is not active" },
          },
        }],
      },
    ];
    const result = transformHistory(raw);
    const part = result[0]!.parts[0]!;
    expect(part.type).toBe("tool_use");
    expect(part.toolState).toBe("error");
    expect(part.toolError).toBe("HTTP 409 epic_state: epic is not active");
  });

  it("omits toolError when the state carries none", () => {
    const raw = [
      {
        id: "msg_e2",
        type: "assistant",
        parts: [{ type: "tool", tool: { name: "bash", state: { status: "completed" } } }],
      },
    ];
    const result = transformHistory(raw);
    expect(result[0]!.parts[0]!.toolError).toBeUndefined();
  });
});

describe("queueMessage files (Epic 68 U1.6.8)", () => {
  it("omits files from the request body when none are attached", async () => {
    global.fetch = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ messageID: "m1" }), { status: 200 }),
    );
    await messagesApi.queueMessage("ws-1", "ses-1", "plain");
    const body = JSON.parse((global.fetch as ReturnType<typeof vi.fn>).mock.calls[0]![1]!.body as string);
    expect(body).toEqual({ text: "plain" });
  });

  it("carries files[] as a top-level field when provided", async () => {
    global.fetch = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ messageID: "m2" }), { status: 200 }),
    );
    const files = ["/workspace/uploads/11111111-2222-3333-4444-555555555555-a.txt"];
    await messagesApi.queueMessage("ws-1", "ses-1", "with file", files);
    const body = JSON.parse((global.fetch as ReturnType<typeof vi.fn>).mock.calls[0]![1]!.body as string);
    expect(body).toEqual({ text: "with file", files });
  });
});

// Issue #1307 (review r1 finding 2): the omission notice must be
// USER-VISIBLE — custom file parts previously vanished in transformHistory.
describe("transformHistory file notices", () => {
  it("keeps a downgraded image file part as a file_notice carrying the notice text", () => {
    const raw = [
      {
        id: "msg_img",
        type: "user",
        parts: [
          { type: "custom", id: "p1", custom: { kind: "file", data: { type: "file", mime: "image/png", filename: "shot.png", omitted: true, notice: "[image omitted] switch to a vision-capable model to continue." } } },
        ],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts[0]!.type).toBe("file_notice");
    expect(result[0]!.parts[0]!.text).toContain("[image omitted]");
    expect(result[0]!.parts[0]!.text).toContain("shot.png");
  });

  it("renders a plain file metadata part as a file_notice line", () => {
    const raw = [
      {
        id: "msg_img2",
        type: "assistant",
        parts: [
          { type: "custom", id: "p2", custom: { kind: "file", data: { type: "file", mime: "image/png", filename: "chart.png" } } },
        ],
      },
    ];
    const result = transformHistory(raw);
    expect(result[0]!.parts[0]!.type).toBe("file_notice");
    expect(result[0]!.parts[0]!.text).toContain("chart.png");
    expect(result[0]!.parts[0]!.text).toContain("image/png");
  });

  it("still drops custom parts of other kinds", () => {
    const raw = [
      {
        id: "msg_c",
        type: "assistant",
        parts: [
          { type: "custom", id: "p3", custom: { kind: "other", data: { x: 1 } } },
        ],
      },
    ];
    const result = transformHistory(raw);
    expect(result).toHaveLength(0);
  });
});

// --- opencode 2.4.5 pin: the golden contract history (issue #730 family,
// tsk-cozy-wolfhound-rushes) ---
//
// The 2.4.5 binary renamed the file tools' input key: write carries
// {"path", "content"} where 1.x carried {"filePath", "content"}. The
// golden fixture (history-2-4-5-tool-parts.fixture.json) is the served
// contract JSON for a real 2.4.5 write round (source fixture:
// pkg/agent/opencode/testdata/history_2_4_5_store_tool.json, live
// capture). These tests pin the translation path: the tool input —
// the written file's content — must survive transformHistory intact,
// because the session view renders the file content FROM it.
describe("transformHistory — 2.4.5 tool parts (golden fixture)", () => {
  it("carries the write tool's input (the file content) through the translation", () => {
    const result = transformHistory(fixtures245.messages);
    expect(result).toHaveLength(2);

    const assistant = result.find((m) => m.role === "assistant")!;
    const toolPart = assistant.parts.find((p) => p.type === "tool_use")!;
    expect(toolPart.text).toBe("write");
    expect(toolPart.toolState).toBe("completed");
    expect(toolPart.toolOutput).toBe("Wrote file successfully: /exchange/plan-2307.json");
    expect(toolPart.toolStartedAt).toBe("2026-12-13T07:22:32.426Z");
    // THE PIN: the input — the file being written — rides the part.
    // This is what the degraded rendering lost (name + output only).
    expect(toolPart.input).toEqual({
      path: "/exchange/plan-2307.json",
      content: '{\n  "plan": "cozy-wolfhound",\n  "step": 1\n}\n',
    });
  });

  it("keeps the user message and assistant text", () => {
    const result = transformHistory(fixtures245.messages);
    const user = result.find((m) => m.role === "user")!;
    expect(user.parts[0]!.text).toBe("write the plan file");
    const assistant = result.find((m) => m.role === "assistant")!;
    expect(assistant.parts.some((p) => p.type === "text" && p.text === "Writing the plan file now.")).toBe(true);
  });

  it("preserves the tool callId — the reconnect boundary gate keys on it", () => {
    const result = transformHistory(fixtures245.messages);
    const toolPart = result.flatMap((m) => m.parts).find((p) => p.type === "tool_use")!;
    expect(toolPart.toolCallId).toBe("call_01a26e48206876cc8588aeef9ecdcaa5");
  });
});
