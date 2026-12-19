// Issue #2385 render pins — the history path must render the dead turn
// and the model_switch. Born-red: the pre-fix transform dropped both
// messages, so neither rendered in the history path.
//
// Behavior-merge note (2026-12-19, the #2417 supersession): the failed
// turn renders through the LANDED B2 arm — MessageBubble's
// TurnFailureMarker (data-testid="turn-failure", "Turn failed" + the
// verbatim reason), keyed on the envelope transformHistory threads onto
// Message.error. The original ⚠️ sessionErrorText bubble and its
// live/history class-equality pin were dropped in the merge: landing
// both render arms would double-render every failed turn, and the
// landed marker is the authoritative shape (MessageBubble.turnFailure.
// test.tsx holds its dedicated pins). What remains #2385's own delta
// here: the whole fixture renders through the REAL render path — the
// verbatim 429 visible via the marker, the model_switch divider, the
// dead turn's neighbors intact — never a silent gap.
import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "../../test/utils";
import { MessageList } from "./MessageList";
import { transformHistory } from "../../api/messages";
import fixture2385 from "../../api/history-error-modelswitch.fixture.json";

const FIXED_NOW = new Date("2026-12-16T21:30:00Z").getTime();

vi.mock("../../hooks/useNow", () => ({
  useNow: () => FIXED_NOW,
}));

describe("#2385 history render — the dead turn is visible", () => {
  it("renders the verbatim 429 through the landed turn-failure marker — never a silent gap", () => {
    render(<MessageList messages={transformHistory(fixture2385.messages)} />);
    const marker = screen.getByTestId("turn-failure");
    expect(marker).toBeVisible();
    // The landed marker's label + the VERBATIM gateway reason (the
    // diagnosis the 2026-12-16 incident lost).
    expect(marker.textContent).toContain("Turn failed");
    expect(marker.textContent).toContain("No deployments available for selected model");
    expect(marker.textContent).toContain("glm-5.3-flash");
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
});
