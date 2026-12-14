import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { render } from "../../test/utils";
import { MessagePart } from "./MessagePart";
import { extractMessageText } from "./MessageBubble";
import type { MessagePart as MessagePartType } from "../../api/types";

// The class-level guard for issue #730's part-shape drift family
// (owner directive 2026-12-13, tsk-cozy-wolfhound-rushes).
//
// The 2.4.5 pin landed with tool calls rendering degraded
// ("[Tool: write] Output: …") because the renderer keyed file-content
// rendering on a field that drifted (filePath → path) and nothing
// reddened: no test asserted that an input-bearing tool part renders
// its input. This matrix crosses EVERY chat part type with every
// input-bearing tool kind the platform's pinned opencode wires have
// ever emitted (1.x filePath key, 2.4.5 path key, command/url/JSON
// shapes) and asserts the class invariant on BOTH surfaces:
//
//   1. the session view RENDERS the input's content once the tool pane
//      is opened (LazyDetails defers mounting — the user-visible rule),
//   2. the copy line (extractMessageText) NEVER falls back to the
//      silent "[Tool: X] Output: …" form for a part carrying input —
//      an Input section is always present, with an explicit loud
//      [unrendered] marker when the input cannot be summarized.
//
// A future opencode input-shape drift that reaches the renderer makes
// cells of this matrix fail — the degradation cannot land silently.

const fileContent = '{\n  "plan": "cozy-wolfhound",\n  "step": 1\n}\n';

interface ToolKind {
  label: string;
  text: string;
  input: unknown;
  /** A distinctive string that MUST appear in the rendered DOM and the
   *  copy text when the input is rendering (not silently dropped). */
  marker: string;
}

const toolKinds: ToolKind[] = [
  { label: "bash command (1.x + 2.4.5)", text: "bash", input: { command: "ls -la /workspace" }, marker: "ls -la /workspace" },
  { label: "shell command (2.4.5 rename)", text: "shell", input: { command: "echo port-245" }, marker: "echo port-245" },
  { label: "write, 2.4.5 path key", text: "write", input: { path: "/exchange/plan-2307.json", content: fileContent }, marker: "cozy-wolfhound" },
  { label: "write, 1.x filePath key", text: "write", input: { filePath: "/w/plan.json", content: "legacy-payload" }, marker: "legacy-payload" },
  { label: "write, snake_case file_path key", text: "write", input: { file_path: "/w/plan.json", content: "snake-payload" }, marker: "snake-payload" },
  // jsdom note: react-diff-viewer-continued does not paint its line
  // text in the jsdom DOM (the diff surface is layout-dependent); the
  // DOM leg for edit asserts the DIFF BRANCH mounted instead, and the
  // copy leg carries the oldString/newString strings.
  { label: "edit, 2.4.5 (path + old/new)", text: "edit", input: { path: "/tmp/ws/plan.md", oldString: "cozy-wolfhound", newString: "bold-marmot" }, marker: "bold-marmot" },
  { label: "read, path-only", text: "read", input: { path: "/w/foo.go" }, marker: "/w/foo.go" },
  { label: "web, url", text: "webfetch", input: { url: "https://example.com/docs" }, marker: "https://example.com/docs" },
  { label: "generic JSON args", text: "grep", input: { pattern: "wolfhound", include: "*.go" }, marker: "wolfhound" },
];

const partTypes = ["tool_use", "tool_call"] as const;

describe("class guard — input-bearing tool parts render their input (issue #730 family)", () => {
  describe.each(partTypes)("part type %s", (partType) => {
    it.each(toolKinds)("renders $label in the session view once opened", async ({ text, input, marker }) => {
      const part = { type: partType, text, input, toolState: "completed" } as MessagePartType;
      render(<MessagePart part={part} isUser={false} />);
      // The tool pane mounts its content lazily on first open (the
      // user-visible rule): open it, then the input's marker must be
      // in the DOM. The edit diff renders its branch surface (the diff
      // viewer does not paint line text in jsdom).
      await userEvent.click(screen.getByText(new RegExp(`✓ ${text}( |$)`)));
      if (text === "edit") {
        await waitFor(() => expect(document.querySelector('[class*="react-diff-"]')).not.toBeNull());
        return;
      }
      await waitFor(() => {
        expect(screen.getAllByText((_, el) => el?.textContent?.includes(marker) ?? false).length).toBeGreaterThan(0);
      });
    });

    it.each(toolKinds)("copy text carries the input for $label — never the silent fallback", ({ text, input, marker }) => {
      const part = { type: partType, text, input, toolState: "completed" } as MessagePartType;
      const copy = extractMessageText([part]);
      expect(copy).toContain(`[Tool: ${text}]`);
      expect(copy).toContain("Input:");
      expect(copy).toContain(marker);
    });
  });

  it("inputless tool parts keep the bare copy line (no Input section, no marker)", () => {
    expect(extractMessageText([{ type: "tool_use", text: "read", toolOutput: "file.go" }]))
      .toBe("[Tool: read]\nOutput: file.go");
    expect(extractMessageText([{ type: "tool_use", text: "read" }])).toBe("[Tool: read]");
  });

  it("an unextractable input renders a LOUD marker in the copy line, never silence", () => {
    // Input present but empty — the summary cannot extract anything.
    const copy = extractMessageText([{ type: "tool_use", text: "write", input: "", toolOutput: "done" }]);
    expect(copy).toContain("[Tool: write]");
    expect(copy).toContain("Input:");
    expect(copy).toContain("[unrendered]");
    expect(copy).toContain("Output: done");
  });

  it("very long inputs are capped, not dropped", () => {
    const long = "y".repeat(5000);
    const copy = extractMessageText([{ type: "tool_use", text: "write", input: { path: "/w/big.txt", content: long } }]);
    expect(copy).toContain("Input:");
    expect(copy).toContain("y".repeat(100));
    expect(copy.length).toBeLessThan(2000);
  });
});
