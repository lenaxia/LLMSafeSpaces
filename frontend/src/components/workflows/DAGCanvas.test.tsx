// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// The workflow DAG canvas had no tests (coverage audit S11 / gap 10). It
// owns the editor's state: every toolbar add, panel edit and delete must
// be pushed to onSpecChange as a serialized spec, or the Save button saves
// a stale workflow.

import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi } from "vitest";
import { DAGCanvas } from "./DAGCanvas";
import type { WorkflowSpec } from "./dagTypes";

const twoNodeSpec: WorkflowSpec = {
  nodes: [
    { id: "start", type: "script", position: { x: 0, y: 0 }, data: { language: "python", handler: "h1", label: "Fetch" } },
    { id: "end", type: "http", position: { x: 0, y: 200 }, data: { method: "POST", url: "https://hook.example", label: "Notify" } },
  ],
  edges: [{ source: "start", target: "end" }],
};

function lastSpec(fn: ReturnType<typeof vi.fn>): WorkflowSpec {
  expect(fn).toHaveBeenCalled();
  return fn.mock.calls[fn.mock.calls.length - 1]![0] as WorkflowSpec;
}

function renderCanvas(spec: WorkflowSpec) {
  const onSpecChange = vi.fn();
  const utils = render(
    <div style={{ width: 800, height: 600 }}>
      <DAGCanvas spec={spec} onSpecChange={onSpecChange} />
    </div>,
  );
  return { ...utils, onSpecChange };
}

describe("DAGCanvas", () => {
  it("renders the spec's nodes with their labels and type subtitles", async () => {
    renderCanvas(twoNodeSpec);
    expect(await screen.findByText("Fetch")).toBeInTheDocument();
    expect(screen.getByText("Notify")).toBeInTheDocument();
    expect(screen.getByText("python")).toBeInTheDocument();
    expect(screen.getByText("https://hook.example")).toBeInTheDocument();
  });

  it("adds a node from the toolbar with its type's defaults and syncs the spec", async () => {
    const { onSpecChange } = renderCanvas({ nodes: [], edges: [] });
    await userEvent.click(screen.getByRole("button", { name: /Condition/ }));
    const spec = lastSpec(onSpecChange);
    expect(spec.nodes).toHaveLength(1);
    expect(spec.nodes[0]!.type).toBe("condition");
    expect(spec.nodes[0]!.data.conditions).toEqual([{ id: "match", expression: "input.field == 'value'" }]);
    expect(await screen.findByText("1 branches")).toBeInTheDocument();
  });

  it("opens the edit panel on node click and syncs an edit", async () => {
    const { onSpecChange, container } = renderCanvas(twoNodeSpec);
    await screen.findByText("Fetch");
    const nodeEl = container.querySelector('.react-flow__node[data-id="end"]');
    expect(nodeEl).not.toBeNull();
    fireEvent.click(nodeEl!);
    expect(await screen.findByText("http Node")).toBeInTheDocument();

    fireEvent.change(screen.getByDisplayValue("https://hook.example"), { target: { value: "https://hook2.example" } });
    const spec = lastSpec(onSpecChange);
    const end = spec.nodes.find((n) => n.id === "end");
    expect(end?.data.url).toBe("https://hook2.example");
    expect(end?.data.method).toBe("POST");
    expect(spec.edges).toEqual([{ source: "start", target: "end", sourceHandle: undefined }]);
  });

  it("deleting a node drops it and its edges from the synced spec", async () => {
    const { onSpecChange, container } = renderCanvas(twoNodeSpec);
    await screen.findByText("Fetch");
    fireEvent.click(container.querySelector('.react-flow__node[data-id="start"]')!);
    await userEvent.click(await screen.findByTitle("Delete node"));

    const spec = lastSpec(onSpecChange);
    expect(spec.nodes.map((n) => n.id)).toEqual(["end"]);
    expect(spec.edges).toEqual([]);
    await waitFor(() => expect(screen.queryByText("Fetch")).not.toBeInTheDocument());
    expect(screen.queryByText("script Node")).not.toBeInTheDocument();
  });
});
