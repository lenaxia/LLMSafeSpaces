import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueueSection } from "./QueueSection";
import type { QueuedMessage } from "../../hooks/useMessageQueue";

function makeMsg(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "msg_test",
    text: "hello",
    status: "pending",
    sessionId: "ses_1",
    ...overrides,
  };
}

describe("QueueSection", () => {
  it("renders nothing when messages array is empty and not open", () => {
    const { container } = render(<QueueSection messages={[]} onRetry={vi.fn()} onDismiss={vi.fn()} isMobile={false} />);
    expect(container.innerHTML).toBe("");
  });

  it("renders pending messages as user-aligned chat bubbles", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "fix the bug" }), makeMsg({ id: "msg_2", text: "add tests" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("fix the bug")).toBeInTheDocument();
    expect(screen.getByText("add tests")).toBeInTheDocument();
  });

  // tsk-spatial-coach-picnics: a message queued behind a running turn
  // says so (the owner's sends waited 2 h 45 min with no indication).
  it("says a pending message is waiting behind the running turn", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "behind", waitingBehindTurn: true }), makeMsg({ id: "msg_2", text: "plain" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getAllByTestId("queue-waiting-behind-turn")).toHaveLength(1);
    expect(screen.getByText(/Waiting for the running turn/)).toBeInTheDocument();
  });

  it("renders error messages with line-through text", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    const el = screen.getByText("hello");
    expect(el.closest("p")?.className).toContain("line-through");
  });

  it("shows retry button on error messages", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
  });

  it("shows dismiss button on error messages", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  it("does not show retry/dismiss on pending messages", () => {
    render(
      <QueueSection
        messages={[makeMsg()]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Dismiss")).not.toBeInTheDocument();
  });

  it("retry click calls onRetry with message id", async () => {
    const user = userEvent.setup();
    const onRetry = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={onRetry}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    await user.click(screen.getByLabelText("Retry"));
    expect(onRetry).toHaveBeenCalledWith("msg_test");
  });

  it("dismiss click calls onDismiss with message id", async () => {
    const user = userEvent.setup();
    const onDismiss = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={onDismiss}
        isMobile={false}
      />,
    );
    await user.click(screen.getByLabelText("Dismiss"));
    expect(onDismiss).toHaveBeenCalledWith("msg_test");
  });

  it("shows queued count in toggle button", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "first" }), makeMsg({ id: "msg_2", text: "second" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("2 messages queued")).toBeInTheDocument();
  });

  it("auto-closes drawer when messages are cleared", async () => {
    const { rerender } = render(
      <QueueSection
        messages={[makeMsg()]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("1 message queued")).toBeInTheDocument();

    rerender(
      <QueueSection
        messages={[]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );

    expect(screen.queryByText(/queued/)).not.toBeInTheDocument();
  });
});

describe("QueueSection display contract (TUI parity)", () => {
  // In-flight entries (delivering/verifying) never reach this component:
  // useMessageQueue filters them out of displayed state — a message the
  // agent is processing belongs to the conversation, not the queue. The
  // type no longer carries those statuses; pending and error are the
  // only renderable states.
  it("renders pending entries as plain queued bubbles", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "pending", text: "waiting" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("waiting")).toBeInTheDocument();
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
  });

  it("renders error entries with retry affordance", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", text: "failed send", error: "agent unreachable" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("agent unreachable")).toBeInTheDocument();
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  // tsk-basic-abbey-rambles: Stop keeps the queue; discarding it is an
  // explicit, separate choice shown while a turn runs.
  it("offers 'Stop and discard queued messages' only while a turn runs with a queue", async () => {
    const onStopAndDiscard = vi.fn();
    const { rerender } = render(
      <QueueSection messages={[makeMsg()]} onRetry={vi.fn()} onDismiss={vi.fn()} isMobile={false} streaming onStopAndDiscard={onStopAndDiscard} />,
    );
    expect(screen.getByText(/Stop keeps queued messages/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Stop and discard queued messages" }));
    expect(onStopAndDiscard).toHaveBeenCalledTimes(1);

    rerender(<QueueSection messages={[makeMsg()]} onRetry={vi.fn()} onDismiss={vi.fn()} isMobile={false} streaming={false} onStopAndDiscard={onStopAndDiscard} />);
    expect(screen.queryByTestId("queue-stop-choice")).not.toBeInTheDocument();
  });
});
