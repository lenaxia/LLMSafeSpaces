import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { render } from "../../test/utils";
import { MessageBubble } from "./MessageBubble";
import { MessageList } from "./MessageList";
import { transformHistory } from "../../api/messages";

// B5 — compaction completion, the L4 render arm (docs/
// harness-behavior-contract.md §2.9): "the compaction renders as a typed
// history record — never a silent gap in the transcript".
//
// The record's wire shape is the contract's MessageCompaction output
// (type "compaction") — the #2412 evidence fix keeps the 2.x compaction
// record MessageCompaction-shaped with the summary as its PartText
// content (pkg/agent/opencode/compaction_evidence_test.go: "a compaction
// rendered as MessageSystem (or with a lost summary) is the IC-5
// invisible-record shape the B5 suite exists to catch").
//
// Dedicated frontend pins (the rev-2 coverage audit): pre-fix the
// translation filtered every non-user/assistant message — the compaction
// record was DROPPED from the transcript (the silent gap), and its
// summary was never rendered. The typed record card (MessagePart's
// "compaction" branch) is the render arm.

const FIXED_NOW = new Date("2024-06-15T12:00:00Z").getTime();

vi.mock("../../hooks/useNow", () => ({
  useNow: () => FIXED_NOW,
}));

// The transcript sandwich: the record sits between the turns it folded.
const COMPACTION_TRANSCRIPT_WIRE = [
  { id: "msg_u1", type: "user", parts: [{ type: "text", text: "plan the migration" }] },
  {
    id: "msg_a1",
    type: "assistant",
    parts: [{ type: "text", text: "Migration planned: three phases." }],
  },
  {
    // The walked 2.x record (#2412's live-probed shape): type
    // "compaction", the summary as one text part.
    id: "msg_c1",
    type: "compaction",
    createdAt: "2026-12-18T09:00:00.000Z",
    parts: [{ type: "text", text: "## Objective\n\nThe first three phases folded." }],
  },
  { id: "msg_u2", type: "user", parts: [{ type: "text", text: "continue with phase four" }] },
];

describe("B5 render arm — the compaction record renders (MessageBubble)", () => {
  it("the walked 2.x record renders as a TYPED record card with its summary — never a silent gap", () => {
    const messages = transformHistory(COMPACTION_TRANSCRIPT_WIRE);
    // The record SURVIVES the translation (pre-fix it was filtered out —
    // the silent gap).
    const record = messages.find((m) => m.id === "msg_c1")!;
    expect(record).toBeDefined();
    expect(record.parts[0]!.type).toBe("compaction");
    render(<MessageBubble message={record} />);

    const card = screen.getByTestId("compaction-record");
    expect(card).toBeVisible();
    // TYPED: the record's own header distinguishes it from assistant
    // prose — the summary is not silently absorbed into the message
    // list as if the agent had said it.
    expect(card.textContent).toContain("Context compacted");
    // The record's content (the summary) renders verbatim.
    expect(card.textContent).toContain("## Objective");
    expect(card.textContent).toContain("The first three phases folded.");
  });

  it("the V1 CompactionMessage shape (message-level text, no parts) renders the record too", () => {
    const messages = transformHistory([
      { id: "msg_c2", type: "compaction", text: "summary of the earlier turns" },
    ]);
    render(<MessageBubble message={messages[0]!} />);
    const card = screen.getByTestId("compaction-record");
    expect(card.textContent).toContain("summary of the earlier turns");
  });

  it("a summary-less record still renders the typed header — the record is the header, never a gap", () => {
    // pkg/agent/opencode/compaction_evidence_test.go: "a summary-less
    // record still renders as a compaction message". The render arm
    // holds the same rule: the typed header renders even with an empty
    // summary — the IC-5 invisible-record shape must not re-enter
    // through an empty summary.
    const messages = transformHistory([{ id: "msg_c3", type: "compaction" }]);
    expect(messages).toHaveLength(1);
    render(<MessageBubble message={messages[0]!} />);
    const card = screen.getByTestId("compaction-record");
    expect(card.textContent).toContain("Context compacted");
  });

  it("the record is TYPED, not absorbed: assistant prose renders without the record header", () => {
    const messages = transformHistory(COMPACTION_TRANSCRIPT_WIRE);
    const assistant = messages.find((m) => m.id === "msg_a1")!;
    render(<MessageBubble message={assistant} />);
    expect(screen.getByText("Migration planned: three phases.")).toBeVisible();
    expect(screen.queryByTestId("compaction-record")).not.toBeInTheDocument();
  });

  it("the record rides the copy text (a silent loss in the copy line is the #730 class's shape)", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    const messages = transformHistory(COMPACTION_TRANSCRIPT_WIRE);
    const record = messages.find((m) => m.id === "msg_c1")!;
    render(<MessageBubble message={record} />);
    await userEvent.click(screen.getByRole("button", { name: "Copy message" }));
    await vi.waitFor(() => expect(writeText).toHaveBeenCalled());
    const copied = writeText.mock.calls[0]![0] as string;
    expect(copied).toContain("[Compaction]");
    expect(copied).toContain("The first three phases folded.");
  });
});

describe("B5 render arm — the transcript view (MessageList)", () => {
  it("the compaction renders in place between its neighbor turns — no silent gap in the transcript", () => {
    const messages = transformHistory(COMPACTION_TRANSCRIPT_WIRE);
    expect(messages.map((m) => m.id)).toEqual(["msg_u1", "msg_a1", "msg_c1", "msg_u2"]);
    render(<MessageList messages={messages} />);
    expect(screen.getByText("plan the migration")).toBeVisible();
    expect(screen.getByText("Migration planned: three phases.")).toBeVisible();
    // THE ARM: the record renders INSIDE the transcript, in order.
    expect(screen.getByTestId("compaction-record")).toBeVisible();
    expect(screen.getByText("continue with phase four")).toBeVisible();
    // The transcript is complete: four rows, the record among them.
    const rendered = screen.getByRole("log").querySelectorAll("[class*='max-w-']");
    expect(rendered.length).toBeGreaterThanOrEqual(4);
  });
});
