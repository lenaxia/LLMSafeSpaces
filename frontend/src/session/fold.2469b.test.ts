// #2469 iteration 2 — the fold's text-delta join pins over the REAL 2.x
// emission shapes. The runtime trace (first-hand over the pinned opencode
// 2.4.5 AND 2.5.1 binaries through the production chain) proved the
// frames arrive LIVE and phrase-keyed — and rendered NOTHING: the real
// wire's session.text.* family carries NO part id, its PART_DELTA frames
// arrived with an EMPTY partId, and this fold drops every unkeyed delta
// (deltas append to an EXISTING part by id — the documented join). The
// fix derives the part identity at the translator; these pins lock the
// fold-side contract both shapes rely on:
//
//   - the pre-fix defect shape (an unkeyed delta, no announced part)
//     renders NOTHING — the documented drop, pinned so it never silently
//     changes into a wrong-part render;
//   - the post-fix shape (PART_START announces the derived part, the
//     keyed deltas append, the authoritative ended replaces) accumulates
//     the text MID-STREAM — the streaming render.

import { describe, it, expect } from "vitest";
import { create } from "@bufbuild/protobuf";
import { SequencedEventSchema, type SequencedEvent } from "../abi/llmsafespaces/abi/v1/abi_pb";
import {
  EventSchema,
  EventType,
  PartSchema,
  SessionStatus,
  PartType,
  type Event,
  type Part,
} from "../abi/llmsafespaces/abi/v1/contract_pb";
import { applySequenced, newFold, type SessionFold } from "./fold";

function ev(partial: Partial<Event>): Event {
  return create(EventSchema, { sessionId: "s0", ...partial } as Parameters<typeof create>[1]);
}

function seq(n: number, event?: Event): SequencedEvent {
  return create(SequencedEventSchema, { seq: BigInt(n), event });
}

function textPart(id: string, text: string): Part {
  return create(PartSchema, { id, type: PartType.TEXT, payload: { case: "text", value: text } });
}

function apply(fold: SessionFold, e: Event): boolean {
  return applySequenced(fold, seq(nextSeq++, e));
}

let nextSeq = 1;

function visible(fold: SessionFold, sessionId = "s0"): string {
  const snap = fold.sessions.get(sessionId);
  if (!snap) return "";
  return snap.inFlightParts.map((p) => (p.payload.case === "text" ? p.payload.value : "")).join("");
}

describe("#2469 the fold's text-delta join over the real emission shapes", () => {
  it("PIN: an UNKEYED delta (the pre-fix real-wire shape) renders nothing — the documented drop", () => {
    const fold = newFold();
    // The pre-fix emission: PART_DELTA with an empty partId, no part ever
    // announced (the captured session.text.* stream through the old arm).
    apply(fold, ev({ type: EventType.PART_DELTA, delta: "the " }));
    apply(fold, ev({ type: EventType.PART_DELTA, delta: "stub relay" }));
    expect(visible(fold)).toBe("");
  });

  it("PIN: the announced part + keyed deltas accumulate MID-STREAM (the post-fix shape)", () => {
    const fold = newFold();
    const derived = "txt_msg_2469_0"; // derivedTextPartID's shape
    apply(fold, ev({ type: EventType.PART_START, partId: derived, part: textPart(derived, "") }));
    apply(fold, ev({ type: EventType.PART_DELTA, partId: derived, delta: "the " }));
    // Mid-stream: the FIRST delta is already the rendered text.
    expect(visible(fold)).toBe("the ");
    apply(fold, ev({ type: EventType.PART_DELTA, partId: derived, delta: "stub relay" }));
    expect(visible(fold)).toBe("the stub relay");
  });

  it("PIN: the authoritative ended replaces the accumulated deltas (the reconnect/partial case)", () => {
    const fold = newFold();
    const derived = "txt_msg_2469_0";
    apply(fold, ev({ type: EventType.PART_START, partId: derived, part: textPart(derived, "") }));
    apply(fold, ev({ type: EventType.PART_DELTA, partId: derived, delta: "the st" }));
    // The wire's ended carries the FULL text: the keyed replace lands it.
    apply(fold, ev({ type: EventType.PART_END, partId: derived, part: textPart(derived, "the stub relay acknowledges the turn") }));
    expect(visible(fold)).toBe("the stub relay acknowledges the turn");
  });

  it("PIN: a delta for an UNKNOWN part id still drops (never invents a part from a keyed delta alone)", () => {
    const fold = newFold();
    apply(fold, ev({ type: EventType.PART_DELTA, partId: "txt_unknown_0", delta: "orphan" }));
    expect(visible(fold)).toBe("");
  });

  it("PIN: the idle clear still retires the in-flight parts after the completed turn", () => {
    const fold = newFold();
    const derived = "txt_msg_2469_0";
    apply(fold, ev({ type: EventType.PART_START, partId: derived, part: textPart(derived, "") }));
    apply(fold, ev({ type: EventType.PART_DELTA, partId: derived, delta: "done" }));
    apply(fold, ev({ type: EventType.SESSION_STATUS, status: SessionStatus.IDLE }));
    const snap = fold.sessions.get("s0");
    expect(snap?.inFlightParts).toHaveLength(0);
  });
});
