import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { render } from "../../test/utils";
import { OrchestratorRemovalDialog } from "./OrchestratorRemovalDialog";
import { isOrchestratorSession } from "../../lib/orchestrator";
import type { SessionListItem } from "../../api/types";

const row = (id: string, extra: Partial<SessionListItem> = {}): SessionListItem => ({
  id, title: id, messageCount: 1, status: "idle", hasUnread: false, ...extra,
});

const sessions = [
  row("orch"),
  row("plain"),
  row("child", { parentId: "plain" }),
  row("worker", { origin: "worker" }),
  row("shelved", { archived: true }),
];

describe("OrchestratorRemovalDialog", () => {
  it("offers only eligible successors and hands the role to the chosen one", async () => {
    const onDecide = vi.fn();
    render(<OrchestratorRemovalDialog open onOpenChange={() => {}} action="delete" sessionId="orch" sessions={sessions} onDecide={onDecide} />);
    const select = screen.getByLabelText("Hand the role to");
    const options = Array.from((select as HTMLSelectElement).options).map((o) => o.value).filter(Boolean);
    expect(options).toEqual(["plain"]);
    await userEvent.selectOptions(select, "plain");
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(onDecide).toHaveBeenCalledWith({ successor: "plain" });
  });

  it("starts a fresh orchestrator", async () => {
    const onDecide = vi.fn();
    render(<OrchestratorRemovalDialog open onOpenChange={() => {}} action="archive" sessionId="orch" sessions={sessions} onDecide={onDecide} />);
    await userEvent.click(screen.getByRole("button", { name: "Start fresh and archive" }));
    expect(onDecide).toHaveBeenCalledWith({ replace: "fresh" });
  });
});

describe("isOrchestratorSession", () => {
  it("matches the harness id or the short id of a set pointer only", () => {
    const o = { state: "set" as const, sessionId: "ses_1", shortId: "brave-otter" };
    expect(isOrchestratorSession(o, "ses_1")).toBe(true);
    expect(isOrchestratorSession(o, "brave-otter")).toBe(true);
    expect(isOrchestratorSession(o, "ses_2")).toBe(false);
    expect(isOrchestratorSession({ state: "pending" }, "ses_1")).toBe(false);
    expect(isOrchestratorSession(undefined, "ses_1")).toBe(false);
  });
});
