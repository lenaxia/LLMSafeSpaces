// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// The workflow DAG editor's node panel had no tests (coverage audit S11 /
// gap 10). Every edit must reach onChange as the node's full data merged
// with the change: DAGCanvas replaces the node's data with it and
// serializes the spec from that, so a dropped key is a dropped field.

import { render, screen, fireEvent } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi } from "vitest";
import { NodeEditPanel } from "./NodeEditPanel";
import type { FlowNode } from "./dagTypes";

function flowNode(type: string, data: Record<string, unknown>): FlowNode {
  return { id: `${type}-1`, type, position: { x: 0, y: 0 }, data } as FlowNode;
}

function renderPanel(node: FlowNode | null) {
  const onChange = vi.fn();
  const onDelete = vi.fn();
  const onClose = vi.fn();
  const utils = render(<NodeEditPanel node={node} onChange={onChange} onDelete={onDelete} onClose={onClose} />);
  return { ...utils, onChange, onDelete, onClose };
}

describe("NodeEditPanel", () => {
  it("renders nothing without a selected node", () => {
    const { container } = renderPanel(null);
    expect(container).toBeEmptyDOMElement();
  });

  it("edits a script node's handler and language, keeping the rest of its data", () => {
    const { onChange } = renderPanel(flowNode("script", { language: "python", handler: "old", label: "S" }));
    expect(screen.getByText("script Node")).toBeInTheDocument();
    expect(screen.getByDisplayValue("script-1")).toHaveAttribute("readonly");

    fireEvent.change(screen.getByDisplayValue("old"), { target: { value: "def handler(i): return i" } });
    expect(onChange).toHaveBeenLastCalledWith("script-1", { language: "python", handler: "def handler(i): return i", label: "S" });

    fireEvent.change(screen.getByDisplayValue("Python"), { target: { value: "node" } });
    expect(onChange).toHaveBeenLastCalledWith("script-1", { language: "node", handler: "old", label: "S" });
  });

  it("parses max attempts as a number and clears it when emptied", () => {
    const { onChange } = renderPanel(flowNode("script", { language: "python", handler: "h", maxAttempts: 2 }));
    const input = screen.getByDisplayValue("2");
    fireEvent.change(input, { target: { value: "5" } });
    expect(onChange).toHaveBeenLastCalledWith("script-1", { language: "python", handler: "h", maxAttempts: 5 });
    fireEvent.change(input, { target: { value: "" } });
    expect(onChange).toHaveBeenLastCalledWith("script-1", { language: "python", handler: "h", maxAttempts: undefined });
  });

  it("deletes the node and closes the panel", async () => {
    const { onDelete, onClose } = renderPanel(flowNode("http", { url: "https://x" }));
    await userEvent.click(screen.getByTitle("Delete node"));
    expect(onDelete).toHaveBeenCalledWith("http-1");
    expect(onClose).toHaveBeenCalled();
  });

  it("adds and removes HTTP headers", async () => {
    const { onChange } = renderPanel(flowNode("http", { method: "POST", url: "https://api", headers: { Accept: "json" } }));
    await userEvent.type(screen.getByPlaceholderText("Header name"), "Authorization");
    await userEvent.type(screen.getByPlaceholderText("Value or {{secrets.NAME}}"), "Bearer t");
    const [removeAccept, add] = screen.getAllByRole("button").slice(-2);
    await userEvent.click(add!);
    expect(onChange).toHaveBeenLastCalledWith("http-1", {
      method: "POST", url: "https://api", headers: { Accept: "json", Authorization: "Bearer t" },
    });
    await userEvent.click(removeAccept!);
    expect(onChange).toHaveBeenLastCalledWith("http-1", { method: "POST", url: "https://api", headers: {} });
  });

  it("does not add a header without a name", async () => {
    const { onChange } = renderPanel(flowNode("http", { url: "https://api" }));
    const buttons = screen.getAllByRole("button");
    await userEvent.click(buttons[buttons.length - 1]!);
    expect(onChange).not.toHaveBeenCalled();
  });

  it("adds, edits and removes condition branches", async () => {
    const conditions = [{ id: "match", expression: "input.x == 1" }];
    const { onChange } = renderPanel(flowNode("condition", { conditions }));
    await userEvent.click(screen.getByText("Add branch"));
    expect(onChange).toHaveBeenLastCalledWith("condition-1", {
      conditions: [...conditions, { id: "branch-2", expression: "" }],
    });
    fireEvent.change(screen.getByDisplayValue("input.x == 1"), { target: { value: "input.x > 2" } });
    expect(onChange).toHaveBeenLastCalledWith("condition-1", { conditions: [{ id: "match", expression: "input.x > 2" }] });
    fireEvent.change(screen.getByDisplayValue("match"), { target: { value: "big" } });
    expect(onChange).toHaveBeenLastCalledWith("condition-1", { conditions: [{ id: "big", expression: "input.x == 1" }] });
  });

  it("shows the session id field only for an existing agent session", () => {
    const { rerender } = renderPanel(flowNode("agent", { prompt: "p", session: "ephemeral" }));
    expect(screen.queryByPlaceholderText("opencode session ID")).not.toBeInTheDocument();
    rerender(
      <NodeEditPanel node={flowNode("agent", { prompt: "p", session: "existing" })} onChange={vi.fn()} onDelete={vi.fn()} onClose={vi.fn()} />,
    );
    expect(screen.getByPlaceholderText("opencode session ID")).toBeInTheDocument();
  });

  it("keeps an invalid output schema as text instead of dropping it", () => {
    const { onChange } = renderPanel(flowNode("agent", { prompt: "p", enforceStructuredOutput: true, outputSchema: { type: "object" } }));
    const schema = screen.getByPlaceholderText(/"type":"object"/);
    fireEvent.change(schema, { target: { value: '{"type":' } });
    expect(onChange).toHaveBeenLastCalledWith("agent-1", { prompt: "p", enforceStructuredOutput: true, outputSchema: '{"type":' });
    fireEvent.change(schema, { target: { value: '{"type":"string"}' } });
    expect(onChange).toHaveBeenLastCalledWith("agent-1", { prompt: "p", enforceStructuredOutput: true, outputSchema: { type: "string" } });
  });
});
