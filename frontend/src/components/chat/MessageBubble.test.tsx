import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { screen, waitFor, act } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { render } from "../../test/utils";
import { MessageBubble, extractMessageText } from "./MessageBubble";
import { transformHistory } from "../../api/messages";
import fixtures245 from "../../api/history-2-4-5-tool-parts.fixture.json";
import type { Message } from "../../api/types";

const FIXED_NOW = new Date("2024-06-15T12:00:00Z").getTime();

vi.mock("../../hooks/useNow", () => ({
  useNow: () => FIXED_NOW,
}));

describe("MessageBubble", () => {
  it("renders user message with primary background", () => {
    const msg: Message = { id: "1", role: "user", parts: [{ type: "text", text: "Hello" }] };
    render(<MessageBubble message={msg} />);
    expect(screen.getByText("Hello")).toBeInTheDocument();
    const bubble = screen.getByText("Hello").closest("div[class*='bg-']");
    expect(bubble?.className).toContain("bg-primary");
  });

  it("renders assistant message with muted background", () => {
    const msg: Message = { id: "2", role: "assistant", parts: [{ type: "text", text: "Hi there" }] };
    render(<MessageBubble message={msg} />);
    expect(screen.getByText("Hi there")).toBeInTheDocument();
    const bubble = screen.getByText("Hi there").closest("div[class*='bg-']");
    expect(bubble?.className).toContain("bg-muted");
  });

  it("aligns user messages to the right", () => {
    const msg: Message = { id: "1", role: "user", parts: [{ type: "text", text: "Right" }] };
    render(<MessageBubble message={msg} />);
    const wrapper = screen.getByText("Right").closest("div[class*='justify-']");
    expect(wrapper?.className).toContain("justify-end");
  });

  it("aligns assistant messages to the left", () => {
    const msg: Message = { id: "2", role: "assistant", parts: [{ type: "text", text: "Left" }] };
    render(<MessageBubble message={msg} />);
    const wrapper = screen.getByText("Left").closest("div[class*='justify-']");
    expect(wrapper?.className).toContain("justify-start");
  });

  it("renders multiple parts", () => {
    const msg: Message = { id: "3", role: "assistant", parts: [{ type: "text", text: "Part 1" }, { type: "text", text: "Part 2" }] };
    render(<MessageBubble message={msg} />);
    expect(screen.getByText("Part 1")).toBeInTheDocument();
    expect(screen.getByText("Part 2")).toBeInTheDocument();
  });

  describe("overflow containment", () => {
    it("has overflow-hidden to prevent content from escaping bubble", () => {
      const msg: Message = { id: "4", role: "assistant", parts: [{ type: "text", text: "content" }] };
      render(<MessageBubble message={msg} />);
      const bubble = screen.getByText("content").closest("div[class*='overflow-hidden']");
      expect(bubble).not.toBeNull();
    });

    it("has min-w-0 to allow flex shrinking below content width", () => {
      const msg: Message = { id: "5", role: "assistant", parts: [{ type: "text", text: "content" }] };
      render(<MessageBubble message={msg} />);
      const bubble = screen.getByText("content").closest("div[class*='min-w-0']");
      expect(bubble).not.toBeNull();
    });

    it("has break-words to wrap long unbroken strings", () => {
      const msg: Message = { id: "6", role: "user", parts: [{ type: "text", text: "content" }] };
      render(<MessageBubble message={msg} />);
      const bubble = screen.getByText("content").closest("div[class*='break-words']");
      expect(bubble).not.toBeNull();
    });

    it("uses responsive max-width (90% mobile, 80% desktop)", () => {
      const msg: Message = { id: "7", role: "assistant", parts: [{ type: "text", text: "content" }] };
      const { container } = render(<MessageBubble message={msg} />);
      const bubble = container.querySelector("div[class*='max-w-\\[90\\%\\]']");
      expect(bubble).not.toBeNull();
      expect(bubble?.className).toContain("sm:max-w-[80%]");
    });
  });

  describe("copy button", () => {
    beforeEach(() => {
      // @ts-expect-error jsdom doesn't implement clipboard
      navigator.clipboard = { writeText: () => Promise.resolve() };
    });

    afterEach(() => {
      // @ts-expect-error — resetting test spy on read-only property
      delete navigator.clipboard;
    });

    it("renders a copy button with accessible label", () => {
      const msg: Message = { id: "c1", role: "assistant", parts: [{ type: "text", text: "Copy me" }] };
      render(<MessageBubble message={msg} />);
      expect(screen.getByRole("button", { name: /copy message/i })).toBeInTheDocument();
    });

    it("shows check icon after successful copy", async () => {
      const user = userEvent.setup();
      const msg: Message = { id: "c3", role: "assistant", parts: [{ type: "text", text: "Check test" }] };
      render(<MessageBubble message={msg} />);
      await user.click(screen.getByRole("button", { name: /copy message/i }));
      await waitFor(() => {
        expect(screen.getByRole("button", { name: /copied/i })).toBeInTheDocument();
      });
    });

    it("reverts to copy icon after timeout", async () => {
      vi.useFakeTimers();
      const msg: Message = { id: "c4", role: "assistant", parts: [{ type: "text", text: "Timeout test" }] };
      render(<MessageBubble message={msg} />);
      const btn = screen.getByRole("button", { name: /copy message/i });
      await act(async () => { btn.click(); });
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(screen.getByRole("button", { name: /copied/i })).toBeInTheDocument();
      await act(async () => { vi.advanceTimersByTime(2100); });
      expect(screen.getByRole("button", { name: /copy message/i })).toBeInTheDocument();
      vi.useRealTimers();
    });

    it("does not show check icon when clipboard write fails", async () => {
      // @ts-expect-error — overriding read-only clipboard for test
      navigator.clipboard = { writeText: () => Promise.reject(new Error("denied")) };
      const msg: Message = { id: "c5", role: "assistant", parts: [{ type: "text", text: "Fail test" }] };
      render(<MessageBubble message={msg} />);
      const btn = screen.getByRole("button", { name: /copy message/i });
      await act(async () => { btn.click(); });
      expect(screen.getByRole("button", { name: /copy message/i })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /copied/i })).not.toBeInTheDocument();
    });
  });

  describe("extractMessageText", () => {
    it("extracts text from text parts", () => {
      expect(extractMessageText([{ type: "text", text: "hello" }])).toBe("hello");
    });

    it("joins multiple parts with double newline", () => {
      expect(extractMessageText([
        { type: "text", text: "a" },
        { type: "text", text: "b" },
      ])).toBe("a\n\nb");
    });

    it("prefixes thinking parts", () => {
      expect(extractMessageText([{ type: "thinking", text: "hmm" }])).toBe("[Thinking]\nhmm");
    });

    it("formats tool parts with output", () => {
      expect(extractMessageText([{
        type: "tool_use",
        text: "bash",
        toolOutput: "result",
      }])).toBe("[Tool: bash]\nOutput: result");
    });

    // Owner report 2026-11-12 (tsk-copper-archer-rushes): copying a failed
    // tool's transcript text must carry the error (the owner was forced to
    // re-quote errors manually).
    it("formats failed tool parts with their error", () => {
      expect(extractMessageText([{
        type: "tool_use",
        text: "bash",
        toolError: "exit status 1",
      }])).toBe("[Tool: bash]\nError: exit status 1");
    });

    it("formats failed tool parts with error and output", () => {
      expect(extractMessageText([{
        type: "tool_use",
        text: "bash",
        toolError: "exit status 1",
        toolOutput: "stderr noise",
      }])).toBe("[Tool: bash]\nError: exit status 1\nOutput: stderr noise");
    });

    it("formats tool parts without output", () => {
      expect(extractMessageText([{ type: "tool_use", text: "read" }])).toBe("[Tool: read]");
    });

    it("skips empty parts", () => {
      expect(extractMessageText([
        { type: "text", text: "keep" },
        { type: "text" },
      ])).toBe("keep");
    });
  });

  describe("timestamp", () => {
    it("displays 'just now' for a message created at FIXED_NOW", () => {
      const msg: Message = {
        id: "t1",
        role: "user",
        parts: [{ type: "text", text: "Timestamped" }],
        createdAt: new Date(FIXED_NOW).toISOString(),
      };
      render(<MessageBubble message={msg} />);
      expect(screen.getByText("just now")).toBeInTheDocument();
    });

    it("displays minutes ago for a message created 5 minutes before FIXED_NOW", () => {
      const msg: Message = {
        id: "t2",
        role: "user",
        parts: [{ type: "text", text: "Five min" }],
        createdAt: new Date(FIXED_NOW - 5 * 60_000).toISOString(),
      };
      render(<MessageBubble message={msg} />);
      expect(screen.getByTestId("message-timestamp").textContent).toBe("5m ago");
    });

    it("does not render timestamp when createdAt is absent", () => {
      const msg: Message = { id: "t3", role: "user", parts: [{ type: "text", text: "No time" }] };
      const { container } = render(<MessageBubble message={msg} />);
      expect(container.querySelectorAll("[data-testid='message-timestamp']")).toHaveLength(0);
    });

    it("displays clock time for messages older than 60 minutes", () => {
      const msg: Message = {
        id: "t4",
        role: "assistant",
        parts: [{ type: "text", text: "Older" }],
        createdAt: new Date(FIXED_NOW - 2 * 60 * 60 * 1000).toISOString(),
      };
      render(<MessageBubble message={msg} />);
      // Older than 60m on same day → locale time string e.g. "10:00 AM"
      expect(screen.getByTestId("message-timestamp").textContent).toMatch(/\d{1,2}:\d{2}/);
    });
  });

  describe("model name", () => {
    it("displays model name for assistant messages when provided", () => {
      const msg: Message = {
        id: "m1",
        role: "assistant",
        parts: [{ type: "text", text: "Response" }],
        createdAt: new Date(FIXED_NOW).toISOString(),
        modelID: "gpt-4o",
      };
      render(<MessageBubble message={msg} modelName="GPT-4o" />);
      expect(screen.getByText(/gpt-4o/i)).toBeInTheDocument();
    });

    it("does not display model name when modelName prop is undefined", () => {
      const msg: Message = {
        id: "m2",
        role: "assistant",
        parts: [{ type: "text", text: "No model" }],
      };
      const { container } = render(<MessageBubble message={msg} />);
      expect(container.querySelectorAll("[data-testid='message-model']")).toHaveLength(0);
    });

    it("does not display model name for user messages", () => {
      const msg: Message = {
        id: "m3",
        role: "user",
        parts: [{ type: "text", text: "User msg" }],
      };
      const { container } = render(<MessageBubble message={msg} modelName="GPT-4o" />);
      expect(container.querySelectorAll("[data-testid='message-model']")).toHaveLength(0);
    });
  });
});

// --- opencode 2.4.5 pin: the tool-input copy line (issue #730 family,
// tsk-cozy-wolfhound-rushes) ---
//
// Owner report 2026-12-13 (two independent 2.4.5 sessions): copying a
// write tool's transcript yielded only the degraded fallback line —
// "[Tool: write] / Output: Wrote file successfully: …" — the tool NAME
// and OUTPUT with the INPUT (the file content being written, long
// under the file-only payload discipline) entirely missing. The copy
// line must carry the input for tool parts that have one.
describe("extractMessageText — tool input (2.4.5 write)", () => {
  const fileContent = '{\n  "plan": "cozy-wolfhound",\n  "step": 1\n}\n';

  it("includes the write tool's file content when input is present", () => {
    const text = extractMessageText([{
      type: "tool_use",
      text: "write",
      input: { path: "/exchange/plan-2307.json", content: fileContent },
      toolOutput: "Wrote file successfully: /exchange/plan-2307.json",
      toolState: "completed",
    }]);
    expect(text).toContain("[Tool: write]");
    expect(text).toContain("Input:");
    expect(text).toContain(fileContent);
    expect(text).toContain("Output: Wrote file successfully: /exchange/plan-2307.json");
  });

  it("includes the file content for the legacy filePath key too (regression guard)", () => {
    const text = extractMessageText([{
      type: "tool_use",
      text: "write",
      input: { filePath: "/w/plan.json", content: "legacy payload" },
    }]);
    expect(text).toContain("Input:");
    expect(text).toContain("legacy payload");
  });

  it("carries a compact JSON input line for non-file tools", () => {
    const text = extractMessageText([{
      type: "tool_use",
      text: "bash",
      input: { command: "ls -la" },
      toolOutput: "result",
    }]);
    expect(text).toContain("Input:");
    expect(text).toContain("ls -la");
    expect(text).toContain("Output: result");
  });

  it("keeps inputless tool parts unchanged — no Input line appears", () => {
    expect(extractMessageText([{
      type: "tool_use",
      text: "bash",
      toolOutput: "result",
    }])).toBe("[Tool: bash]\nOutput: result");
  });

  it("caps very long file content in the copy line", () => {
    const long = "x".repeat(5000);
    const text = extractMessageText([{
      type: "tool_use",
      text: "write",
      input: { path: "/w/big.txt", content: long },
    }]);
    expect(text).toContain("Input:");
    expect(text.length).toBeLessThan(2000);
    expect(text).toContain("…");
  });
});

// The full chain: the 2.4.5 golden contract history (served API JSON)
// → transformHistory → the rendered bubble. The write tool's file
// content must be VISIBLE in the session view (not only in the copy
// text) — the pre-fix rendering collapsed the input entirely.
describe("session view — 2.4.5 golden history renders the write's file content", () => {
  it("shows the file content in the transcript and in the copy text", async () => {
    const messages = transformHistory(fixtures245.messages);
    render(<MessageBubble message={messages.find((m) => m.role === "assistant")!} />);
    // The tool pane mounts its content lazily on first open. The
    // write-content <pre> is matched directly (multi-line payloads
    // defeat the default text normalizer's whitespace collapsing).
    await userEvent.click(screen.getByText(/✓ write/));
    const fileContent = '{\n  "plan": "cozy-wolfhound",\n  "step": 1\n}\n';
    expect(
      screen.getByText((_, el) => el?.tagName === "PRE" && el?.textContent === fileContent),
    ).toBeInTheDocument();

    const copyButton = screen.getByRole("button", { name: "Copy message" });
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.assign(navigator, { clipboard: { writeText } });
    await userEvent.click(copyButton);
    await waitFor(() => expect(writeText).toHaveBeenCalled());
    const copied = writeText.mock.calls[0]![0] as string;
    expect(copied).toContain("Input:");
    expect(copied).toContain('"plan": "cozy-wolfhound"');
    expect(copied).toContain("Output: Wrote file successfully: /exchange/plan-2307.json");
  });
});
