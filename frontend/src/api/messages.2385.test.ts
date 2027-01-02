// Issue #2385 — history silently dropped every assistant message whose
// only payload is an error (provider 429s, aborted turns) and every
// model_switch event. A dead turn rendered as a transcript stopping at
// its last tool call. The wire was correct (pkg/session.Message.Error +
// contract_gen.go:228); the loss was entirely in transformHistory.
//
// Behavior-merge note (2026-12-19, the #2417 supersession): #2417's
// landed B2 arm already fixed the ERROR half of #2385 — the envelope
// threads verbatim through transformHistory onto Message.error, the
// zero-part turn is kept and MARKED, and MessageBubble renders the
// turn-failure marker + the verbatim reason. The error PART synthesis
// this file originally pinned (⚠️ sessionErrorText bubbles) was dropped
// in the merge — it would double-render every failed turn alongside the
// landed marker. What remains #2385's own delta and is pinned here:
// the MODEL_SWITCH divider, the keep-list survival CONTRACT (the ABI
// walk + disposition-vs-fate cross-check, extended to the landed B2/B5
// arms), and the error-class matrix re-pointed at the landed envelope
// semantics. The golden fixture (the verbatim 429 wire payload from the
// issue) still drives the pins.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { transformHistory, messagesApi } from "./messages";
import fixture2385 from "./history-error-modelswitch.fixture.json";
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
  it("keeps the error-bearing assistant message with its envelope verbatim (the landed B2 arm)", () => {
    const result = transformHistory(fixture2385.messages);
    const dead = result.find((m) => m.id === "dd4383c2");
    expect(dead).toBeDefined();
    expect(dead!.role).toBe("assistant");
    // The error rides the view type (no longer typed out of existence),
    // VERBATIM — the gateway's own words are the diagnosis; MessageBubble
    // renders them in the turn-failure marker (MessageBubble.
    // turnFailure.test.tsx holds that render arm; MessageList.2385.test.
    // tsx renders the whole fixture through it).
    expect(dead!.error).toEqual({
      code: "provider_error",
      message: VERBATIM_429,
    });
    // The dead turn carries NO synthesized error part — the failure
    // marker is the render seam's job (the landed B2 arm), not the
    // transform's. A zero-part turn arrives as a zero-part message.
    expect(dead!.parts).toHaveLength(0);
  });

  it("keeps the model_switch as a system divider with both models (#2385)", () => {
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
// (and the transform) reddens these tests. Dispositions reflect the
// MERGED behavior: #2417's landed B2 arm (error-bearing + zero-part
// assistant turns kept and marked) and B5 arm (the typed compaction
// record) plus #2385's model_switch divider.
const KEEP_LIST_DISPOSITIONS: Record<string, string> = {
  USER: "survives with displayable parts (dropped only when it has no parts and no error)",
  ASSISTANT: "survives with displayable parts OR the turn-failure envelope — empty parts BECAUSE the turn failed are kept with the envelope verbatim, and the unmarked zero-part shape is MARKED (never a clean empty completion)",
  MODEL_SWITCH: "survives as a system divider (role system + systemText) — model changes are attributable in the transcript",
  COMPACTION: "survives as the TYPED compaction record (the B5 render arm) — never absorbed, never a silent gap",
  SHELL: "dropped today — the frontend has no shell-entry surface (documented drop, not an accident)",
  AGENT_SWITCH: "dropped today — the frontend has no agent-switch surface (documented drop, not an accident)",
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

  it("assistant: survives with parts; survives EMPTY parts when an error rides; the UNMARKED zero-part shape is kept and MARKED, never dropped (the landed B2 arm)", () => {
    const withParts = transformHistory([
      { id: "a1", type: "assistant", parts: [{ type: "text", text: "hi" }] },
    ]);
    expect(withParts).toHaveLength(1);
    const deadTurn = transformHistory([
      assistantWithError({ code: "provider_error", message: VERBATIM_429 }),
    ]);
    expect(deadTurn).toHaveLength(1);
    expect(deadTurn[0]!.error).toBeDefined();
    // The drift shape (no envelope — upstream lost the marker): still
    // never a clean empty completion — the transform marks it with the
    // canonical reason mirroring the ONE classifier (#2417's landed arm;
    // the old drop WAS the dishonest render).
    const cleanEmpty = transformHistory([{ id: "a2", type: "assistant", parts: [] }]);
    expect(cleanEmpty).toHaveLength(1);
    expect(cleanEmpty[0]!.error).toEqual({
      code: "empty_completion", // design 0081 §3B
      message: "generation produced no content (empty assistant turn)",
    });
  });

  it("model_switch: survives as a system divider (#2385)", () => {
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

  it("shell, agent_switch, system: dropped today, by documented disposition", () => {
    const raw: ContractMessage[] = [
      { id: "s1", type: "shell", command: "ls", exitCode: 0 },
      { id: "s2", type: "agent_switch", fromAgent: "pi", toAgent: "opencode" },
      { id: "s4", type: "system", text: "note" },
    ];
    expect(transformHistory(raw)).toHaveLength(0);
    for (const key of ["SHELL", "AGENT_SWITCH", "SYSTEM"]) {
      expect(dispositionOf(key)).toContain("dropped today");
    }
  });

  it("compaction: survives as the TYPED record (the landed B5 arm — the old documented drop is superseded)", () => {
    const result = transformHistory([
      { id: "c1", type: "compaction", parts: [{ type: "text", text: "the summary" }] },
      { id: "c2", type: "compaction", text: "the v1 summary" },
      { id: "c3", type: "compaction" },
    ]);
    expect(result).toHaveLength(3);
    expect(result.every((m) => m.parts[0]!.type === "compaction")).toBe(true);
    expect(result[0]!.parts[0]!.text).toBe("the summary");
    expect(result[1]!.parts[0]!.text).toBe("the v1 summary");
    expect(result[2]!.parts[0]!.text).toBe("");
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
      COMPACTION: { id: "c-compaction", type: "compaction", parts: [{ type: "text", text: "x" }] },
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
// aborted). Re-pointed at the landed B2 semantics: every shape SURVIVES
// with its envelope threaded verbatim onto Message.error (normalized to
// both strings — the marker renders whatever the envelope carries); no
// part is synthesized (the marker is the render seam's job). The empty
// error object is the drift shape: the zero-part rule marks it with the
// canonical reason.
const ZERO_PART_REASON = "generation produced no content (empty assistant turn)";
const ERROR_CLASS_MATRIX: Array<{
  name: string;
  error: NonNullable<ContractMessage["error"]>;
  expectEnvelope: { code: string; message: string };
}> = [
  {
    name: "provider_error with the verbatim 429 (the #2385 incident shape)",
    error: { code: "provider_error", message: VERBATIM_429 },
    expectEnvelope: { code: "provider_error", message: VERBATIM_429 },
  },
  {
    name: "provider_error with the canonical zero-part reason (AttachTurnFailure)",
    error: { code: "provider_error", message: ZERO_PART_REASON },
    expectEnvelope: { code: "provider_error", message: ZERO_PART_REASON },
  },
  {
    name: "provider_error with the canonical partial reason (AttachPartialTurnFailure)",
    error: { code: "provider_error", message: "generation ended early — stream broke mid-turn (partial content preserved)" },
    expectEnvelope: { code: "provider_error", message: "generation ended early — stream broke mid-turn (partial content preserved)" },
  },
  {
    name: "aborted turn (ErrCodeAborted — not a provider failure)",
    error: { code: "aborted", message: "user aborted the turn" },
    expectEnvelope: { code: "aborted", message: "user aborted the turn" },
  },
  {
    name: "unknown/other code rides verbatim (any error.code must surface)",
    error: { code: "something_new", message: "mystery failure" },
    expectEnvelope: { code: "something_new", message: "mystery failure" },
  },
  {
    name: "message-only (no code) — the empty code normalizes, the reason stays verbatim",
    error: { message: "only the message" },
    expectEnvelope: { code: "", message: "only the message" },
  },
  {
    name: "code-only (no message) — the code is the last honest text",
    error: { code: "provider_error" },
    expectEnvelope: { code: "provider_error", message: "" },
  },
  {
    name: "empty error object = the drift shape — the zero-part rule marks it, never a clean completion",
    error: {},
    expectEnvelope: { code: "empty_completion", message: ZERO_PART_REASON },
  },
];

describe("#2385 error-class matrix — every adapter error shape survives with its envelope", () => {
  it.each(ERROR_CLASS_MATRIX)("$name", ({ error, expectEnvelope }) => {
    const result = transformHistory([assistantWithError(error)]);
    expect(result).toHaveLength(1);
    const m = result[0]!;
    expect(m.role).toBe("assistant");
    expect(m.error).toEqual(expectEnvelope);
    // No synthesized part: the marker comes from MessageBubble (the
    // landed B2 render arm), keyed on Message.error.
    expect(m.parts).toHaveLength(0);
  });

  it("partial-stream death shape: parts are preserved AND the envelope threads (the marker renders alongside the content)", () => {
    const result = transformHistory([
      {
        id: "msg_partial",
        type: "assistant",
        parts: [{ type: "text", text: "partial answer before the break" }],
        error: { code: "provider_error", message: "stream broke mid-turn" },
      },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.parts).toHaveLength(1);
    expect(result[0]!.parts[0]!.type).toBe("text");
    expect(result[0]!.parts[0]!.text).toBe("partial answer before the break");
    expect(result[0]!.error).toEqual({ code: "provider_error", message: "stream broke mid-turn" });
  });

  it("the total rule: a surviving message with an error keeps it (contract only emits errors on assistant messages)", () => {
    const result = transformHistory([
      { id: "u_err", type: "user", parts: [], error: { code: "aborted", message: "aborted before send" } },
    ]);
    expect(result).toHaveLength(1);
    expect(result[0]!.error).toEqual({ code: "aborted", message: "aborted before send" });
    expect(result[0]!.parts).toHaveLength(0);
  });
});

// Strengthening 4 (adjudication 2026-12-16): BOTH history paths share
// transformHistory — neither may lose the errors or the model_switch.
// getHistory is the non-paginated fallback (useChatStream), getHistoryPage
// the infinite-query hot path (useMessageHistory).
describe("#2385 both history paths preserve the errors + the model_switch", () => {
  beforeEach(() => {
    vi.mocked(getEnv).mockReturnValue({ apiBaseUrl: "http://api.test" });
  });
  afterEach(() => {
    global.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  function expectFixtureSurvival(history: Array<{ id: string; error?: unknown; role?: string }>) {
    const dead = history.find((m) => m.id === "dd4383c2");
    expect(dead, "the verbatim 429 message must survive").toBeDefined();
    expect(dead!.error).toEqual({ code: "provider_error", message: VERBATIM_429 });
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
