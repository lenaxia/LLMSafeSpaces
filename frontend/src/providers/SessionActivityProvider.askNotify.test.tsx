// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// #2152 (the ask-notification outbox): the SSE wiring pin — every
// agent.question / agent.permission event (live ask AND whileAway
// re-present) reaches the browser Notification surface
// (notifyAskOnce), which owns the native leg + the browser-channel
// ack. The provider passes the envelope's contract payload through.

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, act } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { SessionActivityProvider } from "./SessionActivityProvider";
import type { InputRequest } from "../api/types";

let capturedOnEvent: ((data: unknown) => void) | undefined;

vi.mock("../hooks/useUserEventStream", () => ({
  useUserEventStream: (options?: { onEvent?: (data: unknown) => void }) => {
    capturedOnEvent = options?.onEvent;
  },
}));

const notifyAskOnce = vi.fn();
vi.mock("../lib/askNotifications", () => ({
  notifyAskOnce: (...args: unknown[]) => notifyAskOnce(...args),
}));

function renderProvider() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <SessionActivityProvider>
          <div data-testid="child" />
        </SessionActivityProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const questionData: InputRequest = {
  id: "que_1",
  kind: "question",
  question: "Deploy the widget?",
  header: "Deploy",
};

describe("SessionActivityProvider ask-notification wiring (#2152)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    capturedOnEvent = undefined;
  });

  it("routes live question asks to the Notification surface", () => {
    renderProvider();
    act(() => {
      capturedOnEvent!({
        type: "agent.question",
        workspace_id: "ws-1",
        session_id: "sess-1",
        request_id: "que_1",
        data: questionData,
      });
    });
    expect(notifyAskOnce).toHaveBeenCalledTimes(1);
    expect(notifyAskOnce).toHaveBeenCalledWith("ws-1", "que_1", "agent.question", questionData);
  });

  it("routes live permission asks to the Notification surface", () => {
    renderProvider();
    act(() => {
      capturedOnEvent!({
        type: "agent.permission",
        workspace_id: "ws-1",
        session_id: "sess-1",
        request_id: "per_1",
        data: { id: "per_1", kind: "permission", permission: "bash", patterns: ["rm -rf *"] },
      });
    });
    expect(notifyAskOnce).toHaveBeenCalledWith("ws-1", "per_1", "agent.permission", {
      id: "per_1",
      kind: "permission",
      permission: "bash",
      patterns: ["rm -rf *"],
    });
  });

  it("routes whileAway re-presents too (the outbox's re-delivery leg)", () => {
    renderProvider();
    act(() => {
      capturedOnEvent!({
        type: "agent.question",
        workspace_id: "ws-1",
        session_id: "sess-1",
        request_id: "que_1",
        data: questionData,
        whileAway: true,
      });
    });
    expect(notifyAskOnce).toHaveBeenCalledTimes(1);
    expect(notifyAskOnce).toHaveBeenCalledWith("ws-1", "que_1", "agent.question", questionData);
  });
});
