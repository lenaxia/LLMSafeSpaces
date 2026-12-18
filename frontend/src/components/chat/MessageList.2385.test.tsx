// Issue #2385 render pins — the history path must render the dead turn:
// the 429 error bubble (visible, unmistakable) and the model_switch as a
// lightweight system divider. Born-red: the pre-fix transform dropped both
// messages, so neither testid existed in the history render.
//
// Live/history symmetry (fix point 5): the history error bubble and the
// live SSE error surface (ChatPage's sessionErrors → the part.type
// "error" branch in MessagePart) must render through the SAME styling —
// asserted here by class equality between the two shapes.
import { describe, expect, it } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "../../test/utils";
import { MessageList } from "./MessageList";
import { transformHistory } from "../../api/messages";
import fixture2385 from "../../api/history-error-modelswitch.fixture.json";
import type { Message } from "../../api/types";

describe("#2385 history render — the dead turn is visible", () => {
  it("renders the verbatim 429 as a visible error bubble in the history path", () => {
    render(<MessageList messages={transformHistory(fixture2385.messages)} />);
    const bubble = screen.getByTestId("message-error");
    expect(bubble).toBeVisible();
    // The live-stream error surface's styling language (destructive border
    // + tint) — the same classes the SSE sessionErrors bubble renders.
    expect(bubble.className).toContain("border-destructive/30");
    expect(bubble.className).toContain("bg-destructive/10");
    expect(bubble.className).toContain("text-destructive");
    expect(bubble.textContent).toContain("⚠️");
    expect(bubble.textContent).toContain("No deployments available for selected model");
    expect(bubble.textContent).toContain("glm-5.3-flash");
  });

  it("renders model_switch as a lightweight system divider", () => {
    render(<MessageList messages={transformHistory(fixture2385.messages)} />);
    const divider = screen.getByTestId("system-divider");
    expect(divider).toBeVisible();
    expect(divider.textContent).toContain("Switched model: glm-5.3-flash → glm-5.3");
  });

  it("the dead turn's last completed tool call still renders", () => {
    render(<MessageList messages={transformHistory(fixture2385.messages)} />);
    // The tool summary renders "✓ codemode" (status icon + name in one
    // span) — match the name, not the composite line.
    expect(screen.getByText(/codemode/)).toBeInTheDocument();
    expect(screen.getByText("continue the refactor")).toBeInTheDocument();
  });

  it("the history error bubble and the live SSE error bubble agree — same surface, same classes", () => {
    // The live shape (ChatPage sessionErrors on a contract ERROR event):
    const live: Message[] = [
      {
        id: "live-error-1",
        role: "assistant",
        parts: [{ type: "error", text: "⚠️ The provider rate-limited this workspace — retrying shortly" }],
      },
    ];
    // The history shape (the #2385 transform of the verbatim 429 payload):
    const history = transformHistory(fixture2385.messages);
    const { unmount: unmountLive } = render(<MessageList messages={live} />);
    const liveBubble = screen.getByTestId("message-error");
    unmountLive();
    render(<MessageList messages={history} />);
    const historyBubble = screen.getByTestId("message-error");
    // Same branch of MessagePart renders both — the two views cannot drift.
    expect(historyBubble.className).toBe(liveBubble.className);
    expect(historyBubble.getAttribute("data-testid")).toBe(liveBubble.getAttribute("data-testid"));
  });
});
