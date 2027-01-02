// The #2480 G3 parity matrix — the frontend fold plane (plane 4).
//
// The Go matrix (cmd/workspace-agentd/parity_matrix_2480_test.go) asserts
// the harness × plane cells up to and including the SSE proxy's
// data-line encoding; THIS file is the matrix's fourth plane: the
// frontend fold's APPLICATION of each harness's frames. The #2469 mist
// was a missing cell — the opencode harness's events never reached the
// ABI wire, and no tier asked the question at any plane; the fold is the
// last plane the turn crosses, and the matrix must ask the parity
// question of it too, per harness.
//
// ONE implementation parameterized by harness (the bug-to-pin
// procedure's §6 rule): the legs carry only what actually differs — the
// frame sequence the harness's production translation emits onto the
// wire (the exact shapes the Go matrix's sse-proxy cells pin:
// opencode's derived txt_ part id from assistantMessageID + ordinal;
// pi's deterministic pi-msg-N:cN content-index key) — and everything
// else (the decode boundary, the checkpoints, the assertions) is shared.
//
// The boundary is the production one: each frame arrives as the SSE
// proxy's protojson data-line payload, decodes through the generated
// schema (useContractStream's own fromJson op), and applies through the
// REAL fold (applySequenced — not a mirror, not a mock).
//
// BORN-RED (the #2416 discipline): muting fold.ts's PART_DELTA arm
// reddens BOTH harness rows (first-hand, recorded in the worklog) — the
// fold's own forwarding cell, detected per harness.

import { describe, it, expect } from "vitest";
import { fromJson } from "@bufbuild/protobuf";
import { StreamFrameSchema, type SequencedEvent } from "../abi/llmsafespaces/abi/v1/abi_pb";
import { SessionStatus, type Part } from "../abi/llmsafespaces/abi/v1/contract_pb";
import { applySequenced, newFold, type SessionFold } from "./fold";

// The frame shapes below are the PRODUCTION emission shapes — cross-
// referenced: the Go matrix's sse-proxy cells assert these exact
// protojson data-lines are what the two harness parsers produce (the
// matrix's halves cannot drift silently; a shape change on either side
// reds its own cell first).

// The opencode leg: the 2.x flat session.text.* family's emission —
// the part id DERIVED (txt_<assistantMessageID>_<ordinal>, the
// #2469 iteration-2 reconstruction the wire's own keys feed).
function opencodeLeg() {
  const sid = "ses-g3-oc";
  const pid = "txt_msg-g3-oc-1_0";
  const event = (seq: number, ev: Record<string, unknown>): string =>
    `data: ${JSON.stringify({
      event: { seq: String(seq), event: { sessionId: sid, messageId: "msg-g3-oc-1", ...ev } },
    })}\n\n`;
  const part = (text: string) => ({
    id: pid,
    type: "PART_TYPE_TEXT",
    // The protojson form: the oneof's members are top-level fields (the
    // TS `payload` property is the generated in-memory accessor, never
    // the wire's shape).
    text,
  });
  return {
    name: "opencode",
    sessionId: sid,
    partId: pid,
    lastDeltaIdx: 3,
    frames: [
      event(1, { type: "EVENT_TYPE_SESSION_STATUS", status: "SESSION_STATUS_BUSY" }),
      event(2, { type: "EVENT_TYPE_PART_START", partId: pid, part: part("") }),
      event(3, { type: "EVENT_TYPE_PART_DELTA", partId: pid, delta: "par" }),
      event(4, { type: "EVENT_TYPE_PART_DELTA", partId: pid, delta: "ity" }),
      event(5, { type: "EVENT_TYPE_PART_END", partId: pid, part: part("parity") }),
      event(6, { type: "EVENT_TYPE_SESSION_STATUS", status: "SESSION_STATUS_IDLE" }),
    ],
  };
}

// The pi leg: the pi parser's emission — the per-session translator's
// deterministic keys (pi-msg-1 message pseudo-id, the c0 content-index
// part), the full MESSAGE_START/END pair pi's translation carries.
function piLeg() {
  const sid = "ses-g3-pi";
  const pid = "pi-msg-1:c0";
  const event = (seq: number, ev: Record<string, unknown>): string =>
    `data: ${JSON.stringify({
      event: { seq: String(seq), event: { sessionId: sid, messageId: "pi-msg-1", ...ev } },
    })}\n\n`;
  const part = (text: string) => ({
    id: pid,
    type: "PART_TYPE_TEXT",
    // The protojson form: the oneof's members are top-level fields.
    text,
  });
  return {
    name: "pi",
    sessionId: sid,
    partId: pid,
    lastDeltaIdx: 4,
    frames: [
      event(1, { type: "EVENT_TYPE_SESSION_STATUS", status: "SESSION_STATUS_BUSY" }),
      event(2, { type: "EVENT_TYPE_MESSAGE_START" }),
      event(3, { type: "EVENT_TYPE_PART_START", partId: pid, part: part("") }),
      event(4, { type: "EVENT_TYPE_PART_DELTA", partId: pid, delta: "par" }),
      event(5, { type: "EVENT_TYPE_PART_DELTA", partId: pid, delta: "ity" }),
      event(6, { type: "EVENT_TYPE_PART_END", partId: pid, part: part("parity") }),
      event(7, { type: "EVENT_TYPE_MESSAGE_END" }),
      event(8, { type: "EVENT_TYPE_SESSION_STATUS", status: "SESSION_STATUS_IDLE" }),
    ],
  };
}

/** The production decode boundary: one SSE data-line → the decoded
 * StreamFrame (useContractStream's own fromJson op — the parsed-JSON
 * body the transport hands it). */
function decode(dataLine: string): SequencedEvent | null {
  const payload = dataLine.replace(/^data: /, "").trim();
  const frame = fromJson(StreamFrameSchema, JSON.parse(payload));
  if (frame.frame.case !== "event") return null;
  return frame.frame.value;
}

function readPartText(p: Part): string {
  return p.payload?.case === "text" ? p.payload.value : "";
}

function foldSession(fold: SessionFold, sid: string) {
  const snap = fold.sessions.get(sid);
  expect(snap, `the fold has no row for ${sid} — the frames never crossed the fold`).toBeDefined();
  return snap!;
}

describe("#2480 G3 parity matrix — the frontend fold plane, per harness", () => {
  for (const leg of [opencodeLeg(), piLeg()]) {
    it(`harness=${leg.name}/plane=frontend-fold — the turn's frames apply, the deltas accumulate keyed, the liveness pair closes`, () => {
      const fold = newFold();

      // Mid-turn: the deltas landed KEYED — the in-flight part carries
      // the streamed sum before the turn's tail arrives. The pre-#2475
      // signature was exactly this checkpoint reading "" (the deltas
      // dropped — unkeyed — at the fold): the cell exists to redden on
      // it, per harness.
      for (let i = 0; i <= leg.lastDeltaIdx; i++) {
        const seqed = decode(leg.frames[i]!);
        expect(seqed, `frame ${i} did not decode as an event frame`).not.toBeNull();
        expect(applySequenced(fold, seqed!), `frame ${i} was discarded by the fold`).toBe(true);
      }
      const mid = foldSession(fold, leg.sessionId);
      expect(mid.status).toBe(SessionStatus.BUSY);
      const midPart = mid.inFlightParts.find((p) => p.id === leg.partId);
      expect(midPart, `no in-flight part keyed ${leg.partId} — ${leg.name}'s part frames never crossed the fold`).toBeDefined();
      expect(readPartText(midPart!)).toBe("parity");

      // The tail: the authoritative end lands the full part, the
      // liveness pair closes (idle — the fold's own clear arm), and the
      // turn leaves NO stale render state.
      for (let i = leg.lastDeltaIdx + 1; i < leg.frames.length; i++) {
        const seqed = decode(leg.frames[i]!);
        expect(seqed).not.toBeNull();
        expect(applySequenced(fold, seqed!)).toBe(true);
      }
      const end = foldSession(fold, leg.sessionId);
      expect(end.status).toBe(SessionStatus.IDLE);
      expect(end.inFlightParts).toHaveLength(0);
    });
  }
});
