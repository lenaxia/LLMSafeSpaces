import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "../../test/utils";
import { MessagePart } from "./MessagePart";
import { originLabel, queuedRanLabel } from "./MessageOriginBadge";

vi.mock("../../lib/shiki", () => ({
  highlight: vi.fn().mockResolvedValue(null),
}));

// tsk-outland-yoke-covers: every user-role message carries the v2 origin
// envelope. The owner's own sends render no "sent by" badge; every
// automated origin does; a message that ran well after it was queued shows
// "queued X, ran Y" — and the envelope line itself never renders as text.

const env = (fields: Record<string, string>) =>
  `<!-- lsp:agent-message-v2 ${JSON.stringify(fields)} -->`;

const AUTOMATED = [
  "auto_resume",
  "board_wake",
  "board_nudge",
  "board_charter",
  "board_redispatch",
  "pause_directive",
  "ask_answer",
  "resume_nudge",
  "session_notify",
  "session_create",
  "model_call",
  "trigger",
  "relay",
  "workflow",
];

describe("MessagePart origin envelope", () => {
  it("the owner's own send: no sent-by badge, envelope stripped", () => {
    render(
      <MessagePart
        part={{ type: "text", text: `${env({ origin: "user", component: "api.prompt_async", outboxId: "ob_1", queuedAt: "2026-12-30T17:33:00.000Z" })}\nContinue` }}
        isUser={true}
        createdAt="2026-12-30T17:33:02.000Z"
      />,
    );
    expect(screen.getByText("Continue")).toBeInTheDocument();
    expect(screen.queryByTestId("message-origin-badge")).not.toBeInTheDocument();
    expect(screen.queryByTestId("message-queued-ran")).not.toBeInTheDocument();
    expect(screen.queryByText(/lsp:agent-message/)).not.toBeInTheDocument();
  });

  it("a user message that ran late shows queued X, ran Y", () => {
    const queuedAt = "2026-12-30T17:33:00.000Z";
    const ranAt = "2026-12-30T20:18:00.000Z";
    render(
      <MessagePart
        part={{ type: "text", text: `${env({ origin: "user", component: "api.prompt_async", queuedAt })}\nContinue` }}
        isUser={true}
        createdAt={ranAt}
      />,
    );
    const late = screen.getByTestId("message-queued-ran");
    expect(late.textContent).toBe(queuedRanLabel(queuedAt, ranAt));
    expect(late.textContent).toMatch(/^queued \d\d:\d\d, ran \d\d:\d\d$/);
    expect(screen.queryByTestId("message-origin-badge")).not.toBeInTheDocument();
  });

  for (const origin of AUTOMATED) {
    it(`origin ${origin} renders "sent by ${originLabel(origin)}"`, () => {
      render(
        <MessagePart
          part={{ type: "text", text: `${env({ origin, component: `test.${origin}`, eventId: "evt_1" })}\nBody text.` }}
          isUser={true}
        />,
      );
      const badge = screen.getByTestId("message-origin-badge");
      expect(badge.getAttribute("data-origin")).toBe(origin);
      expect(screen.getByTestId("message-origin-label").textContent).toContain(`sent by ${originLabel(origin)}`);
      expect(badge.getAttribute("title")).toContain("event evt_1");
      expect(screen.getByText("Body text.")).toBeInTheDocument();
      expect(screen.queryByText(/lsp:agent-message/)).not.toBeInTheDocument();
    });
  }

  it("agent_message keeps the session provenance badge (no duplicate sent-by)", () => {
    render(
      <MessagePart
        part={{ type: "text", text: `${env({ origin: "agent_message", component: "agentd.send_message", fromSession: "ses_a", mode: "injected" })}\nStatus.` }}
        isUser={true}
      />,
    );
    expect(screen.getByTestId("agent-origin-badge").textContent).toContain("message from session ses_a");
    expect(screen.queryByTestId("message-origin-badge")).not.toBeInTheDocument();
  });

  it("a legacy v1 platform line (board wake) badges by its mode", () => {
    render(
      <MessagePart
        part={{ type: "text", text: '<!-- lsp:agent-message-v1 {"mode":"board-wake","entity":"task","entityId":"tsk-a","eventId":"e1"} -->\nBOARD WAKE: task tsk-a moved.' }}
        isUser={true}
      />,
    );
    expect(screen.getByTestId("message-origin-label").textContent).toContain("sent by board wake");
    expect(screen.getByText("BOARD WAKE: task tsk-a moved.")).toBeInTheDocument();
  });

  it("an unknown future origin renders verbatim", () => {
    render(
      <MessagePart part={{ type: "text", text: `${env({ origin: "future_writer" })}\nx` }} isUser={true} />,
    );
    expect(screen.getByTestId("message-origin-label").textContent).toContain("sent by future_writer");
  });
});

describe("queuedRanLabel", () => {
  it("is null under the late threshold, missing or malformed times", () => {
    expect(queuedRanLabel("2026-12-30T17:33:00.000Z", "2026-12-30T17:33:59.000Z")).toBeNull();
    expect(queuedRanLabel(undefined, "2026-12-30T17:33:59.000Z")).toBeNull();
    expect(queuedRanLabel("2026-12-30T17:33:00.000Z", undefined)).toBeNull();
    expect(queuedRanLabel("nope", "2026-12-30T17:33:59.000Z")).toBeNull();
  });

  it("names the queued date when the run crossed a day", () => {
    const got = queuedRanLabel("2026-12-28T10:00:00.000Z", "2026-12-30T10:00:00.000Z");
    expect(got).toMatch(/^queued \S+ \d+ \d\d:\d\d, ran \d\d:\d\d$/);
  });
});
