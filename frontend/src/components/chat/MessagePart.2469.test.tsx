// #2469 symptom 2, shape 1 — the question's raw-JSON render shape.
//
// Owner report (issuecomment-7987992861): an ask rendered as the ✗
// error-arm marker followed by the literal questions JSON blob (the
// header/question/options structure as text) — the QuestionPrompt UI's
// shape discarded by the tool-part renderer. These pins hold the render
// transform at the owning layer (MessagePart's tool_use arm): a
// question-shaped tool part renders the STRUCTURED question card (the
// QuestionPrompt's presentation vocabulary — header, question, option
// chips), never the raw JSON dump, on BOTH render paths (history's
// tool_use and the live StreamPart mapped to tool_use by ChatView).
// Shape-keyed (the questions payload), never name-keyed: harness/tool
// drift cannot re-break the render.
//
// Born-red: the structured-card pins RED against the pre-fix renderer
// (the generic ToolDetails arm dumped the input as JSON); the
// non-question regression guards are pre-green (the generic arm
// untouched).

import { describe, beforeEach, afterEach, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "../../test/utils";
import { MessagePart } from "./MessagePart";

vi.mock("../../env", () => ({
  getEnv: () => ({ apiBaseUrl: "/api/v1", turnstileSiteKey: "" }),
  loadEnv: async () => ({ apiBaseUrl: "/api/v1", turnstileSiteKey: "" }),
}));

vi.mock("../../lib/shiki", () => ({
  highlight: vi.fn().mockResolvedValue(null),
}));

const ASK_PAYLOAD = {
  questions: [
    {
      header: "Deployment",
      question: "Which environment should the release target?",
      options: ["staging", "production", "abort"],
    },
  ],
};

describe("#2469 question tool-call render shape", () => {
  let consoleSpy: ReturnType<typeof vi.spyOn>;
  beforeEach(() => {
    consoleSpy = vi.spyOn(console, "error").mockImplementation(() => {});
  });
  afterEach(() => {
    consoleSpy.mockRestore();
  });

  it("PIN — the error-arm question renders the structured card, never the JSON dump (the owner's shape)", () => {
    render(
      <MessagePart
        part={{
          type: "tool_use",
          name: "question",
          toolState: "error",
          toolError: "ask unresolved: session lost",
          input: ASK_PAYLOAD,
        }}
        isUser={false}
      />,
    );

    // The shape is preserved: header, question, options visible.
    expect(screen.getByTestId("question-tool-card")).toBeVisible();
    expect(screen.getByTestId("question-tool-card-item")).toBeVisible();
    expect(screen.getByText("Deployment")).toBeVisible();
    expect(screen.getByText("Which environment should the release target?")).toBeVisible();
    expect(screen.getAllByTestId("question-tool-card-option")).toHaveLength(3);
    expect(screen.getByText("staging")).toBeVisible();

    // The dump is gone: the literal JSON blob never renders as text.
    expect(screen.queryByText(JSON.stringify(ASK_PAYLOAD))).toBeNull();
    expect(document.body.textContent).not.toContain('"questions"');

    // The ask's terminal state still surfaces (the sibling error block).
    expect(screen.getByText(/ask unresolved/)).toBeVisible();
  });

  it("PIN — the bare-array ask shape renders the same structured card", () => {
    render(
      <MessagePart
        part={{
          type: "tool_use",
          name: "ask_user",
          toolState: "completed",
          input: {
            question: "Proceed with the migration?",
            options: ["yes", "no"],
          },
        }}
        isUser={false}
      />,
    );
    expect(screen.getByTestId("question-tool-card")).toBeVisible();
    expect(screen.getByText("Proceed with the migration?")).toBeVisible();
    expect(screen.getAllByTestId("question-tool-card-option")).toHaveLength(2);
    expect(document.body.textContent).not.toContain('"question"');
  });

  it("PIN — a non-question tool keeps the generic rendering (no misrendered guess)", () => {
    render(
      <MessagePart
        part={{
          type: "tool_use",
          name: "bash",
          toolState: "completed",
          input: { command: "ls -la", description: "list files" },
        }}
        isUser={false}
      />,
    );
    expect(screen.queryByTestId("question-tool-card")).toBeNull();
    expect(screen.getByText(/bash/)).toBeVisible();
  });

  it("PIN — a payload without question text is NOT the ask shape (the generic arm stands)", () => {
    render(
      <MessagePart
        part={{
          type: "tool_use",
          name: "weird_tool",
          toolState: "completed",
          input: { questions: [{ header: "h", options: ["a"] }] },
        }}
        isUser={false}
      />,
    );
    expect(screen.queryByTestId("question-tool-card")).toBeNull();
  });
});
