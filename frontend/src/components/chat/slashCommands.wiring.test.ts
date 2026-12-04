// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { SLASH_COMMANDS, errorText } from "./slashCommands";
import type { SlashCommandContext } from "./slashCommands";
import { ApiClientError } from "../../api/client";

// slashCommands.wiring.test.ts — #2145: the ACTION-WIRING pins, one per
// composer slash command. The UI layer (Composer.slash.test.tsx) pins
// keypress→command dispatch with the adapter module mocked; THIS layer
// runs the real command `run` against the REAL api adapters
// (workspacesApi → api client → request builder) with only `fetch`
// stubbed at the network edge — asserting the exact method/URL/body
// each command puts on the wire and the observable result (notice
// callback, cache invalidation, page callback).
//
// The legs beyond the network edge are pinned on the Go side:
//   actions union forwarding — api/internal/handlers/proxy_actions_test.go
//     (TestSessionAction_UnionForwardedVerbatim);
//   compact execution (the #2145 fix: ONE mechanism, the V1 summarize
//     route via compactSession) — cmd/workspace-agentd
//     TestOpencodeActor_Compact_* + TestMCPCompact_*.

type RecordedCall = { url: string; init: RequestInit };

let fetchMock: ReturnType<typeof vi.fn>;
const calls: RecordedCall[] = [];
const responses: { status: number; body: unknown }[] = [];

interface CtxMocks {
  ctx: SlashCommandContext;
  openOptionsDrawer: ReturnType<typeof vi.fn>;
  openHelp: ReturnType<typeof vi.fn>;
  onNewSession: ReturnType<typeof vi.fn>;
  onAbort: ReturnType<typeof vi.fn>;
  notify: ReturnType<typeof vi.fn>;
  invalidateSessions: ReturnType<typeof vi.fn>;
}

function makeCtx(overrides: Partial<SlashCommandContext> = {}): CtxMocks {
  const mocks = {
    openOptionsDrawer: vi.fn(),
    openHelp: vi.fn(),
    onNewSession: vi.fn(),
    onAbort: vi.fn(),
    notify: vi.fn(),
    invalidateSessions: vi.fn(),
  };
  const ctx: SlashCommandContext = {
    workspaceId: "ws-1",
    sessionId: "ses-1",
    ...mocks,
    ...overrides,
  };
  return { ctx, ...mocks };
}

function command(id: string) {
  const cmd = SLASH_COMMANDS.find((c) => c.id === id);
  if (!cmd) throw new Error(`no slash command ${id}`);
  return cmd;
}

/** The single network call a command made (fails loudly otherwise). */
function soleCall(): RecordedCall {
  const [call] = calls;
  if (calls.length !== 1 || !call) {
    throw new Error(`expected exactly one fetch call, got ${calls.length}`);
  }
  return call;
}

async function bodyOf(call: RecordedCall): Promise<Record<string, unknown>> {
  return JSON.parse(String(call.init.body)) as Record<string, unknown>;
}

function respondOnce(status: number, body: unknown) {
  responses.push({ status, body });
}

describe("slash-command action wiring (#2145 — one pin per command)", () => {
  beforeEach(() => {
    calls.length = 0;
    responses.length = 0;
    fetchMock = vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      const next = responses.shift() ?? { status: 200, body: {} };
      return {
        ok: next.status < 400,
        status: next.status,
        statusText: "stub",
        json: async () => next.body,
        text: async () => (next.body === undefined ? "" : JSON.stringify(next.body)),
      };
    });
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("/compact POSTs the protojson union member to the actions route and reports success", async () => {
    respondOnce(200, { sessionId: "ses-1" });
    const m = makeCtx();
    const ctx = m.ctx;

    await command("compact").run("", ctx);

    const call = soleCall();
    expect(call.init.method).toBe("POST");
    expect(call.url).toBe("/api/v1/workspaces/ws-1/sessions/ses-1/actions");
    // Exactly one union member, no discriminator field — a `type` key
    // is silently discarded by the protojson decoder and the oneof
    // stays unset (guaranteed action.unknown 501).
    expect(await bodyOf(call)).toEqual({ compact: {} });
    expect(ctx.notify).toHaveBeenCalledWith({ kind: "info", text: expect.stringContaining("Compaction requested") });
  });

  it("/compact renders the nested 501 body through the real ApiClientError path", async () => {
    // The actions route's error body is {"error":{code,capability,detail}}
    // — ApiClientError's message renders as [object Object]-class noise
    // unless errorText digs into the documented shape.
    respondOnce(501, {
      error: {
        code: "not_supported",
        capability: "abi.actions",
        detail: "typed actions require AGENTD_STATE_AUTHORITY (design 0055 M4/D4: single delivery regime)",
      },
    });
    const m = makeCtx();
    const ctx = m.ctx;

    await command("compact").run("", ctx);

    expect(ctx.notify).toHaveBeenCalledWith({
      kind: "error",
      text: expect.stringContaining("AGENTD_STATE_AUTHORITY"),
    });
    const first = m.notify.mock.calls[0];
    if (!first) throw new Error("no notify call recorded");
    const notice = first[0] as { text: string };
    expect(notice.text).not.toContain("[object Object]");
  });

  it("/rename PUTs the title route, invalidates the sessions cache, and reports the new title", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("rename").run("  Weekly review  ", ctx);

    const call = soleCall();
    expect(call.init.method).toBe("PUT");
    expect(call.url).toBe("/api/v1/workspaces/ws-1/sessions/ses-1/title");
    expect(await bodyOf(call)).toEqual({ title: "Weekly review" });
    expect(ctx.invalidateSessions).toHaveBeenCalled();
    expect(ctx.notify).toHaveBeenCalledWith({
      kind: "info",
      text: expect.stringContaining("Weekly review"),
    });
  });

  it("/rename with no args surfaces usage and never touches the network", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("rename").run("   ", ctx);

    expect(calls).toHaveLength(0);
    expect(ctx.notify).toHaveBeenCalledWith({ kind: "error", text: expect.stringContaining("Usage: /rename") });
  });

  it("/model opens the options drawer (composer-local, no network)", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("model").run("", ctx);

    expect(calls).toHaveLength(0);
    expect(ctx.openOptionsDrawer).toHaveBeenCalled();
  });

  it("/new routes to the page's new-session callback (no network here)", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("new").run("", ctx);

    expect(calls).toHaveLength(0);
    expect(ctx.onNewSession).toHaveBeenCalled();
  });

  it("/abort routes to the composer's existing abort path (no network here)", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("abort").run("", ctx);

    expect(calls).toHaveLength(0);
    expect(ctx.onAbort).toHaveBeenCalled();
  });

  it("/help opens the local overlay (no network)", async () => {
    const m = makeCtx();
    const ctx = m.ctx;

    await command("help").run("", ctx);

    expect(calls).toHaveLength(0);
    expect(ctx.openHelp).toHaveBeenCalled();
  });

  it("the registry is fully pinned: every command id above has a wiring test", () => {
    // The audit's machine check (#2145): a command added to
    // SLASH_COMMANDS without an action-wiring pin fails here.
    const pinned = new Set([
      "compact",
      "rename",
      "model",
      "new",
      "abort",
      "help",
    ]);
    for (const cmd of SLASH_COMMANDS) {
      expect(pinned.has(cmd.id)).toBe(true);
    }
    expect(SLASH_COMMANDS.length).toBe(pinned.size);
  });

  it("errorText digs the nested detail out of a real ApiClientError", () => {
    const err = new ApiClientError(501, {
      error: { code: "not_supported", capability: "abi.actions", detail: "the detail text" },
    } as never);
    expect(errorText(err)).toContain("the detail text");
    expect(errorText(err)).toContain("abi.actions");
  });
});
