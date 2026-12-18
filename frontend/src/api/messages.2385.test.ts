// Issue #2385 — history silently dropped every assistant message whose
// only payload is an error (provider 429s, aborted turns) and every
// model_switch event. A dead turn rendered as a transcript stopping at
// its last tool call. The wire was correct (pkg/session.Message.Error +
// contract_gen.go:228); the loss was entirely in transformHistory.
//
// These pins are born-red: against the pre-fix transform, the golden
// fixture (history-error-modelswitch.fixture.json — the verbatim 429
// payload from the issue) loses the error message and the model_switch,
// and every test here fails.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { transformHistory, messagesApi } from "./messages";
import fixture2385 from "./history-error-modelswitch.fixture.json";
import { sessionErrorText } from "../lib/sessionErrorText";
import { MessageType } from "../abi/llmsafespaces/abi/v1/contract_pb";
import { getEnv } from "../env";
import type { ContractMessage } from "./messages";

vi.mock("../env", () => ({
  getEnv: vi.fn(),
}));

const originalFetch = global.fetch;

// The incident's error-bearing message: EMPTY parts BECAUSE the turn died.
const VERBATIM_429 =
  '429: {"message":"No deployments available for selected model, Try again in 300 seconds. Passed model=glm-5.3-flash. ...","type":"None","param":"None","code":"429"}';

function assistantWithError(error: NonNullable<ContractMessage["error"]>, extra?: Partial<ContractMessage>): ContractMessage {
  return { id: "msg_err", type: "assistant", parts: [], error, ...extra };
}

describe("transformHistory — #2385 golden fixture (error-bearing assistant + model_switch)", () => {
  it("keeps the error-bearing assistant message and maps the error onto the view", () => {
    const result = transformHistory(fixture2385.messages);
    const dead = result.find((m) => m.id === "dd4383c2");
    expect(dead).toBeDefined();
    expect(dead!.role).toBe("assistant");
    // The error rides the view type (fix point 1: no longer typed out of
    // existence), verbatim — the gateway's own words are the diagnosis.
    expect(dead!.error).toEqual({
      code: "provider_error",
      message: VERBATIM_429,
    });
    // Fix point 2: empty parts are kept because the turn FAILED — the
    // message carries the synthesized error part instead of vanishing.
    expect(dead!.parts).toHaveLength(1);
    expect(dead!.parts[0]!.type).toBe("error");
    expect(dead!.parts[0]!.text).toContain("⚠️");
    expect(dead!.parts[0]!.text).toContain("No deployments available for selected model");
    expect(dead!.parts[0]!.text).toContain("glm-5.3-flash");
  });

  it("keeps the model_switch as a system divider with both models", () => {
    const result = transformHistory(fixture2385.messages);
    const sw = result.find((m) => m.id === "e1760b54");
    expect(sw).toBeDefined();
    expect(sw!.role).toBe("system");
    expect(sw!.systemText).toBe("Switched model: glm-5.3-flash → glm-5.3");
  });

  it("still renders the dead turn's last completed tool call (no regression)", () => {
    const result = transformHistory(fixture2385.messages);
    const toolMsg = result.find((m) => m.id === "a7224ea8");
    expect(toolMsg).toBeDefined();
    expect(toolMsg!.parts[0]!.type).toBe("tool_use");
    expect(toolMsg!.parts[0]!.text).toBe("codemode");
    expect(toolMsg!.parts[0]!.toolState).toBe("completed");
  });

  it("keeps healthy user messages alongside the dead turn", () => {
    const result = transformHistory(fixture2385.messages);
    const user = result.find((m) => m.id === "msg_user_fixture1");
    expect(user).toBeDefined();
    expect(user!.role).toBe("user");
    expect(user!.parts[0]!.text).toBe("continue the refactor");
  });
});

// Strengthening 1 (adjudication 2026-12-16): the zero-parts filter's
// survival set is a DOCUMENTED CONTRACT, not a patch — every MessageType
// the frozen ABI (frontend/src/abi/.../contract_pb.ts, the same generated
// enum ChatPage consumes) can emit has an explicit disposition here. A
// future message type added to the contract without updating this table
// (and the transform) reddens these tests.
const KEEP_LIST_DISPOSITIONS: Record<string, string> = {
  USER: "survives with displayable parts (dropped only when it has no parts and no error)",
  ASSISTANT: "survives with displayable parts OR an error — the #2385 fix point: empty parts BECAUSE the turn failed are kept",
  MODEL_SWITCH: "survives as a system divider (role system + systemText) — model changes are attributable in the transcript",
  SHELL: "dropped today — the frontend has no shell-entry surface (documented drop, not an accident)",
  AGENT_SWITCH: "dropped today — the frontend has no agent-switch surface (documented drop, not an accident)",
  COMPACTION: "dropped today — compaction surfaces via the session's context banner, not the transcript",
  SYSTEM: "dropped today — contract system notes have no frontend surface yet",
};

describe("#2385 keep-list survival contract — every contract MessageType has a documented disposition", () => {
  function dispositionOf(key: string): string {
    const d = KEEP_LIST_DISPOSITIONS[key];
    if (!d) {
      throw new Error(
        `undocumented MessageType in the keep-list contract: ${key} — ` +
          "add a disposition to KEEP_LIST_DISPOSITIONS and teach transformHistory its fate",
      );
    }
    return d;
  }

  function wireType(key: string): string {
    return key.replace(/^MESSAGE_TYPE_/, "").toLowerCase();
  }

  it("walks the generated contract enum: every serializable type has a disposition", () => {
    const keys = Object.values(MessageType)
      .filter((v): v is number => typeof v === "number")
      .map((v) => MessageType[v] as string)
      .filter((k) => k !== "UNSPECIFIED"); // proto zero — never serialized
    expect(keys.length).toBeGreaterThanOrEqual(7);
    for (const key of keys) {
      expect(dispositionOf(key), key).toBeTruthy();
    }
  });

  it("user: survives with parts, drops when empty (displayability)", () => {
    const kept = transformHistory([
      { id: "u1", type: "user", parts: [{ type: "text", text: "hi" }] },
    ]);
    expect(kept.map((m) => m.id)).toEqual(["u1"]);
    const dropped = transformHistory([{ id: "u2", type: "user", parts: [] }]);
    expect(dropped).toHaveLength(0);
    expect(dispositionOf("USER")).toContain("dropped only when it has no parts and no error");
  });

  it("assistant: survives with parts; survives EMPTY parts when an error rides (#2385); drops empty parts without error", () => {
    expect(dispositionOf("ASSISTANT")).toContain("OR an error");
    const withParts = transformHistory([
      { id: "a1", type: "assistant", parts: [{ type: "text", text: "hi" }] },
    ]);
    expect(withParts).toHaveLength(1);
    const deadTurn = transformHistory([
      assistantWithError({ code: "provider_error", message: VERBATIM_429 }),
    ]);
    expect(deadTurn).toHaveLength(1);
    expect(deadTurn[0]!.error).toBeDefined();
    const cleanEmpty = transformHistory([{ id: "a2", type: "assistant", parts: [] }]);
    expect(cleanEmpty).toHaveLength(0);
  });

  it("model_switch: survives as a system divider", () => {
    expect(dispositionOf("MODEL_SWITCH")).toContain("system divider");
    const result = transformHistory([
      {
        id: "sw1",
        type: "model_switch",
        fromModel: { id: "m-a" },
        toModel: { id: "m-b" },
      },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.role).toBe("system");
    expect(result[0]!.systemText).toBe("Switched model: m-a → m-b");
  });

  it("model_switch: the pi store shape (fromModel nil — pi records only the to-side) still divides", () => {
    // pkg/agent/pi translate.go maps model_change entries through
    // ModelSwitchMessage(id, nil, to) — fromModel is absent on the wire
    // for pi-leg sessions; the divider must not invent one.
    const result = transformHistory([
      { id: "sw-pi", type: "model_switch", toModel: { id: "glm-5.3", provider: "fixture" } },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.role).toBe("system");
    expect(result[0]!.systemText).toBe("Switched model: glm-5.3");
    const bare = transformHistory([{ id: "sw-bare", type: "model_switch" }]);
    expect(bare).toHaveLength(1);
    expect(bare[0]!.systemText).toBe("Model switched");
  });

  it("shell, agent_switch, compaction, system: dropped today, by documented disposition", () => {
    const raw: ContractMessage[] = [
      { id: "s1", type: "shell", parts: [], command: "ls", exitCode: 0 } as unknown as ContractMessage,
      { id: "s2", type: "agent_switch", fromAgent: "pi", toAgent: "opencode" } as unknown as ContractMessage,
      { id: "s3", type: "compaction", text: "compacted" } as unknown as ContractMessage,
      { id: "s4", type: "system", text: "note" } as unknown as ContractMessage,
    ];
    expect(transformHistory(raw)).toHaveLength(0);
    for (const key of ["SHELL", "AGENT_SWITCH", "COMPACTION", "SYSTEM"]) {
      expect(dispositionOf(key)).toContain("dropped today");
    }
  });

  it("the transform's actual fates agree with the documented dispositions (survive/drop) for every type", () => {
    // The strongest form of the contract: for every generated MessageType,
    // transformHistory's real verdict must MATCH the disposition's survive/
    // drop verdict. A future type that slips into the transform without a
    // disposition (or a disposition that drifts from the transform) reddens
    // here — the keep-list cannot silently rot.
    const displayable: Partial<Record<string, ContractMessage>> = {
      USER: { id: "c-user", type: "user", parts: [{ type: "text", text: "x" }] },
      ASSISTANT: { id: "c-assistant", type: "assistant", parts: [{ type: "text", text: "x" }] },
      MODEL_SWITCH: { id: "c-model_switch", type: "model_switch", fromModel: { id: "a" }, toModel: { id: "b" } },
    };
    const keys = Object.values(MessageType)
      .filter((v): v is number => typeof v === "number")
      .map((v) => MessageType[v] as string)
      .filter((k) => k !== "UNSPECIFIED");
    for (const key of keys) {
      const disposition = dispositionOf(key);
      const shape = displayable[key] ??
        { id: `c-${key}`, type: wireType(key), parts: [{ type: "text", text: "x" }] } as unknown as ContractMessage;
      const survived = transformHistory([shape]);
      if (disposition.startsWith("dropped today")) {
        expect(survived, `${key}: documented dropped, transform kept it`).toHaveLength(0);
      } else {
        expect(survived.length, `${key}: documented surviving, transform dropped it`).toBeGreaterThan(0);
      }
    }
  });
});

// Strengthening 3 (adjudication 2026-12-16): the pins are parametrized over
// the ERROR CLASSES the adapter can emit — the enumeration source is the
// adapter's own error surface (pkg/session/turnfailure.go: provider_error,
// aborted) plus the total rule that ANY error.code must surface.
const ERROR_CLASS_MATRIX: Array<{
  name: string;
  error: NonNullable<ContractMessage["error"]>;
  expectText: string;
}> = [
  {
    name: "provider_error with the verbatim 429 (the #2385 incident shape)",
    error: { code: "provider_error", message: VERBATIM_429 },
    expectText: "No deployments available for selected model",
  },
  {
    name: "provider_error with the canonical zero-part reason (AttachTurnFailure)",
    error: { code: "provider_error", message: "generation produced no content (empty assistant turn)" },
    expectText: "generation produced no content (empty assistant turn)",
  },
  {
    name: "provider_error with the canonical partial reason (AttachPartialTurnFailure)",
    error: { code: "provider_error", message: "generation ended early — stream broke mid-turn (partial content preserved)" },
    expectText: "stream broke mid-turn",
  },
  {
    name: "aborted turn (ErrCodeAborted — not a provider failure)",
    error: { code: "aborted", message: "user aborted the turn" },
    expectText: "user aborted the turn",
  },
  {
    name: "unknown/other code rides verbatim (any error.code must surface)",
    error: { code: "something_new", message: "mystery failure" },
    expectText: "mystery failure",
  },
  {
    name: "message-only (no code)",
    error: { message: "only the message" },
    expectText: "only the message",
  },
  {
    name: "code-only (no message) — the code is the last honest text",
    error: { code: "provider_error" },
    expectText: "provider_error",
  },
  {
    name: "empty error object falls back to the generic failure line",
    error: {},
    expectText: "The agent hit an unexpected error",
  },
];

describe("#2385 error-class matrix — every adapter error shape survives as the bubble", () => {
  it.each(ERROR_CLASS_MATRIX)("$name", ({ error, expectText }) => {
    const result = transformHistory([assistantWithError(error)]);
    expect(result).toHaveLength(1);
    const m = result[0]!;
    expect(m.role).toBe("assistant");
    expect(m.error).toEqual(error);
    expect(m.parts).toHaveLength(1);
    expect(m.parts[0]!.type).toBe("error");
    expect(m.parts[0]!.text).toMatch(/^⚠️ /);
    expect(m.parts[0]!.text).toContain(expectText);
  });

  it("partial-stream death shape: parts are preserved AND the error part rides after them", () => {
    const result = transformHistory([
      {
        id: "msg_partial",
        type: "assistant",
        parts: [{ type: "text", text: "partial answer before the break" }],
        error: { code: "provider_error", message: "stream broke mid-turn" },
      },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts).toHaveLength(2);
    expect(result[0]!.parts[0]!.type).toBe("text");
    expect(result[0]!.parts[0]!.text).toBe("partial answer before the break");
    expect(result[0]!.parts[1]!.type).toBe("error");
    expect(result[0]!.parts[1]!.text).toContain("stream broke mid-turn");
  });

  it("the total rule: a surviving message with an error ALWAYS gets the bubble (contract only emits errors on assistant messages)", () => {
    const result = transformHistory([
      { id: "u_err", type: "user", parts: [], error: { code: "aborted", message: "aborted before send" } },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts[0]!.type).toBe("error");
  });

  it("the bubble text mapping is the SHARED live-surface mapping (sessionErrorText)", () => {
    // Live/history symmetry (fix point 5): the same (code, message) through
    // the shared mapping must yield the same text both surfaces render.
    expect(sessionErrorText("provider_error", VERBATIM_429)).toContain("No deployments available");
    const bubble = transformHistory([assistantWithError({ code: "provider_error", message: VERBATIM_429 })])[0]!;
    expect(bubble.parts[0]!.text).toBe(`⚠️ ${sessionErrorText("provider_error", VERBATIM_429)}`);
  });
});

// Strengthening 4 (adjudication 2026-12-16) + fix point 4: BOTH history
// paths share transformHistory — neither may lose the errors. getHistory
// is the non-paginated fallback (useChatStream), getHistoryPage the
// infinite-query hot path (useMessageHistory).
describe("#2385 both history paths preserve the errors", () => {
  beforeEach(() => {
    vi.mocked(getEnv).mockReturnValue({ apiBaseUrl: "http://api.test" });
  });
  afterEach(() => {
    global.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  function expectFixtureSurvival(history: Array<{ id: string; error?: unknown; parts: Array<{ type: string }>; role?: string }>) {
    const dead = history.find((m) => m.id === "dd4383c2");
    expect(dead, "the verbatim 429 message must survive").toBeDefined();
    expect(dead!.error).toBeDefined();
    expect(dead!.parts.some((p) => p.type === "error")).toBe(true);
    const sw = history.find((m) => m.id === "e1760b54");
    expect(sw, "the model_switch must survive").toBeDefined();
    expect(sw!.role).toBe("system");
  }

  it("getHistory (useChatStream's fallback path)", async () => {
    global.fetch = vi.fn().mockResolvedValue(
      new Response(JSON.stringify(fixture2385.messages), { status: 200, headers: { "Content-Type": "application/json" } }),
    ) as typeof fetch;
    expectFixtureSurvival(await messagesApi.getHistory("ws-1", "ses-1"));
  });

  it("getHistoryPage (the infinite-query hot path, useMessageHistory)", async () => {
    global.fetch = vi.fn().mockResolvedValue(
      new Response(JSON.stringify(fixture2385.messages), {
        status: 200,
        headers: { "Content-Type": "application/json", "X-Next-Cursor": "msg_0042" },
      }),
    ) as typeof fetch;
    const page = await messagesApi.getHistoryPage("ws-1", "ses-1");
    expectFixtureSurvival(page.messages);
    expect(page.nextCursor).toBe("msg_0042");
  });
});
