// The #2469 live-path pins (frontend leg): the session-id join between the
// contract stream's frames and the phrase-keyed chat view.
//
// Root cause (worklog NNNN_2026-12-23_2469-oc-live-streaming.md): the
// transport machinery delivers mid-turn deltas (proven in-process at the
// agentd: tracker → authority → Events), but a frame whose session id the
// pod's phrase replica cannot resolve leaves harness-keyed with NO additive
// internal id — a shape the frontend can never join: the alias map learns
// ONLY pairs (wire ≠ internal), so the phrase-keyed chat view drops every
// such frame (ChatPage's first gate). That was the no-streaming /
// no-live-appearance / reload-required shape. The fix lands at the POD (the
// emission seam registers + converges); these pins lock the frontend's own
// contract:
//
//   1. THE HEAL (the post-fix wire shape): a pair-bearing snapshot teaches
//      the alias; later harness-keyed deltas RESOLVE to the phrase — the
//      fold's phrase row receives the live delta and onEvent hands the
//      phrase id to the render. Live streaming without a reload.
//   2. THE UNJOINABLE SHAPE (the defect shape, documented): a harness-keyed
//      frame with no learned pair keys the fold VERBATIM under the harness
//      id — the seam never invents a mapping (the live plane cannot heal
//      frontend-side; the pod owns the pair emission).
//   3. THE RE-KEY: a harness-keyed row that landed before its pair moves to
//      the phrase key when the pair arrives — the stale row is retired, the
//      phrase row is authoritative.
//
// Honest classification per docs/testing/bug-to-pin-procedure.md: shapes 1
// and 3 are pre-green regression guards (existing alias-machinery behavior
// the fix depends on); shape 2 is the documented drop the pod fix closes.

import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { renderHook, waitFor } from "@testing-library/react";
import { EventType } from "../abi/llmsafespaces/abi/v1/contract_pb";
import { resetSessionAliases } from "../session/sessionAliases";
import { useContractStream } from "./useContractStream";

const WS = "ws-2469";
const PHRASE = "calm-live-phrase";
const HARNESS = "ses_2469_unresolved";

function sseBody(obj: unknown): string {
  return `data: ${JSON.stringify(obj)}\n\n`;
}
function snapshotFrame(atSeq: number, sessions: Array<Record<string, unknown>> = []): string {
  return sseBody({ snapshot: { atSeq: String(atSeq), snapshot: { sessions } } });
}
function eventFrame(seq: number, ev: Record<string, unknown>): string {
  return sseBody({ event: { seq: String(seq), event: ev } });
}
function partDelta(seq: number, sessionId: string, partId: string, delta: string): string {
  return eventFrame(seq, { type: "EVENT_TYPE_PART_DELTA", sessionId, partId, delta });
}

function makeResponse(chunks: string[], opts?: { hangForever?: boolean }) {
  const encoded = chunks.map((c) => new TextEncoder().encode(c));
  let idx = 0;
  const reader = {
    read: (): Promise<{ done: boolean; value?: Uint8Array }> => {
      if (idx >= encoded.length) {
        if (opts?.hangForever) return new Promise<{ done: boolean; value: Uint8Array }>(() => {});
        return Promise.resolve({ done: true });
      }
      return Promise.resolve({ done: false, value: encoded[idx++]! });
    },
    cancel: vi.fn(() => Promise.resolve()),
  };
  return { ok: true, status: 200, body: { getReader: () => reader } };
}

describe("#2469 live-path join pins", () => {
  let fetchRestore: typeof globalThis.fetch;
  let consoleWarnRestore: typeof console.warn;

  beforeEach(() => {
    resetSessionAliases();
    fetchRestore = globalThis.fetch;
    consoleWarnRestore = console.warn;
    console.warn = vi.fn();
  });

  afterEach(() => {
    globalThis.fetch = fetchRestore;
    console.warn = consoleWarnRestore;
    vi.restoreAllMocks();
  });

  it("PIN 1 — the pair rides the wire: harness-keyed deltas resolve to the phrase and reach the view LIVE", async () => {
    // The post-fix pod: the snapshot row carries the pair (phrase +
    // internal); the replica converged, so emission frames carry the
    // phrase — and the heal window's harness-keyed frames (frames in
    // flight during the convergence) resolve through the learned alias.
    globalThis.fetch = vi.fn().mockResolvedValue(
      makeResponse([
        snapshotFrame(7, [
          { sessionId: PHRASE, internalSessionId: HARNESS, status: "SESSION_STATUS_BUSY", inFlightParts: [], pendingInputs: [] },
        ]),
        partDelta(8, HARNESS, "part_1", "tok1 "),
        partDelta(9, PHRASE, "part_1", "tok2 "),
      ]),
    );
    const onEvent = vi.fn();
    renderHook(() => useContractStream(WS, { onEvent }));

    await waitFor(() => expect(onEvent).toHaveBeenCalledTimes(2));

    // The harness-keyed delta RESOLVED: the render sees the phrase id (the
    // chat view's own gate compares exactly this id) — live streaming
    // without a reload.
    expect(onEvent).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ type: EventType.PART_DELTA, sessionId: PHRASE }),
      8n,
    );
    expect(onEvent).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({ type: EventType.PART_DELTA, sessionId: PHRASE }),
      9n,
    );
  });

  it("PIN 2 — the unjoinable shape is the documented drop: no pair, no invented join", async () => {
    // The pre-fix wire shape (the defect): a harness-keyed frame with no
    // learned pair. The seam must NOT invent a mapping — the fold keys the
    // row verbatim under the harness id, and the render receives the
    // harness id (which the phrase-keyed chat view drops). The live plane
    // cannot heal frontend-side; the POD owns emitting the pair (the
    // #2469 fix at the emission seam).
    globalThis.fetch = vi.fn().mockResolvedValue(
      makeResponse([
        snapshotFrame(7),
        eventFrame(8, { type: "EVENT_TYPE_SESSION_STATUS", sessionId: HARNESS, status: "SESSION_STATUS_BUSY" }),
      ]),
    );
    const onEvent = vi.fn();
    const { result } = renderHook(() => useContractStream(WS, { onEvent }));

    await waitFor(() => expect(onEvent).toHaveBeenCalledTimes(1));

    expect(onEvent).toHaveBeenCalledWith(
      expect.objectContaining({ type: EventType.SESSION_STATUS, sessionId: HARNESS }),
      8n,
    );
    // The fold keys it verbatim (never a phrase it does not know) — and
    // the delta-class frames for that key reach the render under the
    // harness id the chat view drops (the reload-required shape).
    expect(result.current.sessions.has(HARNESS)).toBe(true);
    expect(result.current.sessions.has(PHRASE)).toBe(false);
  });

  it("PIN 3 — the re-key: a row that landed before its pair moves to the phrase key (the stale row retires)", async () => {
    // The mid-window shape: the first snapshot predates the replica's
    // convergence (rows harness-keyed); a later snapshot carries the pair.
    // The re-key moves the row to the phrase key and retires the harness
    // duplicate — the phrase-keyed view sees the session.
    globalThis.fetch = vi.fn().mockResolvedValue(
      makeResponse([
        snapshotFrame(7, [{ sessionId: HARNESS, status: "SESSION_STATUS_BUSY", inFlightParts: [], pendingInputs: [] }]),
        snapshotFrame(9, [
          { sessionId: PHRASE, internalSessionId: HARNESS, status: "SESSION_STATUS_BUSY", inFlightParts: [], pendingInputs: [] },
        ]),
        partDelta(10, HARNESS, "part_1", "tok1 "),
      ]),
    );
    const onEvent = vi.fn();
    const { result } = renderHook(() => useContractStream(WS, { onEvent }));

    await waitFor(() => expect(onEvent).toHaveBeenCalledTimes(1));

    expect(onEvent).toHaveBeenCalledWith(
      expect.objectContaining({ type: EventType.PART_DELTA, sessionId: PHRASE }),
      10n,
    );
    // The fold's authoritative row is the phrase key.
    expect(result.current.sessions.has(PHRASE)).toBe(true);
    expect(result.current.sessions.has(HARNESS)).toBe(false);
  });
});
