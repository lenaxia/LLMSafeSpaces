// Design 0081 §3A: the fold holds the exact view a stop's precondition
// carries — the session revision (the seq of the last event folded for
// it) and the emitter-stamped turn ordinal.
import { describe, it, expect } from "vitest";
import { create } from "@bufbuild/protobuf";
import { SequencedEventSchema } from "../abi/llmsafespaces/abi/v1/abi_pb";
import { EventSchema, EventType, SessionStatus } from "../abi/llmsafespaces/abi/v1/contract_pb";
import { applySequenced, applySnapshot, newFold } from "./fold";
import { PodSnapshotSchema, SessionSnapshotSchema, SnapshotFrameSchema } from "../abi/llmsafespaces/abi/v1/abi_pb";

function seqed(n: number, partial: Record<string, unknown>) {
  return create(SequencedEventSchema, {
    seq: BigInt(n),
    event: create(EventSchema, { sessionId: "s1", ...partial } as Parameters<typeof create>[1]),
  });
}

describe("fold — the stop precondition's view (design 0081 §3A)", () => {
  it("revision is the seq of the last event folded for the session", () => {
    const fold = newFold();
    applySequenced(fold, seqed(5, { type: EventType.SESSION_STATUS, status: SessionStatus.BUSY }));
    applySequenced(fold, seqed(9, { type: EventType.PART_START, partId: "p1" }));
    expect(fold.sessions.get("s1")!.revision).toBe(9n);
  });

  it("turnSeq follows the emitter's stamp, so a turn boundary moves the view", () => {
    const fold = newFold();
    applySequenced(fold, seqed(1, { type: EventType.SESSION_STATUS, status: SessionStatus.BUSY, sessionTurnSeq: 3n }));
    expect(fold.sessions.get("s1")!.turnSeq).toBe(3n);
    applySequenced(fold, seqed(2, { type: EventType.SESSION_STATUS, status: SessionStatus.IDLE, sessionTurnSeq: 4n }));
    expect(fold.sessions.get("s1")!.turnSeq).toBe(4n);
    // An unstamped event (an older emitter) never resets the view.
    applySequenced(fold, seqed(3, { type: EventType.PART_START, partId: "p2" }));
    expect(fold.sessions.get("s1")!.turnSeq).toBe(4n);
  });

  it("a snapshot reseed keeps the turn identity and revision (the stop's view after a reconnect)", () => {
    const fold = newFold();
    applySnapshot(fold, create(SnapshotFrameSchema, {
      atSeq: 40n,
      snapshot: create(PodSnapshotSchema, {
        sessions: [create(SessionSnapshotSchema, { sessionId: "s1", status: SessionStatus.BUSY, turnSeq: 7n, revision: 39n })],
      }),
    }));
    const s = fold.sessions.get("s1")!;
    expect(s.turnSeq).toBe(7n);
    expect(s.revision).toBe(39n);
  });
});
