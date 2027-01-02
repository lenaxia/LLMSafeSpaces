// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// sessionsCache.test.ts — the seam's OWN contract pins (the class-level
// regression net for the 2026-12-20 CI bug class: the sessions cache
// migrated from a bare array to the truth-state META shape and four
// files kept assuming the array). Every sanctioned operation's shape
// contract pinned here:
//
//   SC-1  updateSessionsCache maps the BODY and preserves the meta
//         verbatim — born-RED against a meta-dropping updater (the
//         recovering flag resetting is the storm's silence class
//         through the cache seam).
//   SC-2  updateSessionsCache maps a LEGACY bare-array entry in place
//         (the degradation is honest, never a silent skip).
//   SC-3  removeSessionsRow removes the row and preserves the meta
//         (born-RED against the _deleted-marker hack this pin's first
//         draft shipped — a phantom row the sidebar still renders).
//   SC-4  readSessionsRows unwraps the meta AND the legacy array (and
//         nulls on garbage — the scanner's skip is honest there).
//   SC-5  the legacy-tolerance is the DEGRADATION path only: the gate
//         test (sessionsCacheContract.test.ts) forbids production from
//         bypassing the seam; these pins are the seam's own behaviour.

import { describe, expect, it } from "vitest";
import { QueryClient } from "@tanstack/react-query";
import {
  readSessionsCache,
  readSessionsRows,
  removeSessionsRow,
  updateSessionsCache,
} from "./sessionsCache";

const ROW = (id: string, extra: Record<string, unknown> = {}) =>
  ({ id, title: `t-${id}`, messageCount: 1, status: "idle", hasUnread: false, ...extra });

describe("sessionsCache seam contract", () => {
  it("SC-1: updateSessionsCache maps the body and preserves the meta verbatim", () => {
    const qc = new QueryClient();
    qc.setQueryData(["sessions", "ws-1"], {
      sessions: [ROW("a"), ROW("b")],
      recovering: true,
      unknownFresh: 7,
    });

    updateSessionsCache(qc, "ws-1", (r) =>
      r.id === "b" ? { ...r, title: "updated" } : r
    );

    // The strict toEqual: a meta-dropping updater fails HERE (the
    // recovering flag resetting to false is the storm's silence class
    // through the cache seam — born-RED against that variant).
    expect(qc.getQueryData(["sessions", "ws-1"])).toEqual({
      sessions: [ROW("a"), { ...ROW("b"), title: "updated" }],
      recovering: true,
      unknownFresh: 7,
    });
  });

  it("SC-2: updateSessionsCache maps a legacy bare-array entry in place", () => {
    const qc = new QueryClient();
    qc.setQueryData(["sessions", "ws-1"], [ROW("a"), ROW("b")]);

    updateSessionsCache(qc, "ws-1", (r) =>
      r.id === "a" ? { ...r, status: "active" } : r
    );

    expect(qc.getQueryData(["sessions", "ws-1"])).toEqual([
      { ...ROW("a"), status: "active" },
      ROW("b"),
    ]);
  });

  it("SC-2b: updateSessionsCache no-ops a missing entry (writers never fabricate)", () => {
    const qc = new QueryClient();
    updateSessionsCache(qc, "ws-1", (r) => r);
    expect(qc.getQueryData(["sessions", "ws-1"])).toBeUndefined();
  });

  it("SC-3: removeSessionsRow removes the row and preserves the meta", () => {
    const qc = new QueryClient();
    qc.setQueryData(["sessions", "ws-1"], {
      sessions: [ROW("a"), ROW("gone")],
      recovering: true,
      unknownFresh: 3,
    });

    removeSessionsRow(qc, "ws-1", "gone");

    // Born-RED against the _deleted-marker variant: a mapped phantom
    // row (id "gone" still present) fails the exact-length assertion.
    expect(qc.getQueryData(["sessions", "ws-1"])).toEqual({
      sessions: [ROW("a")],
      recovering: true,
      unknownFresh: 3,
    });
    expect(
      (qc.getQueryData(["sessions", "ws-1"]) as { sessions: Array<{ id: string }> }).sessions
    ).toHaveLength(1);
  });

  it("SC-4: readSessionsRows unwraps the meta, the legacy array, and nulls garbage", () => {
    expect(readSessionsRows({ sessions: [ROW("a")], recovering: false, unknownFresh: 0 }))
      .toEqual([ROW("a")]);
    expect(readSessionsRows([ROW("a")])).toEqual([ROW("a")]);
    expect(readSessionsRows(undefined)).toBeNull();
    expect(readSessionsRows({ wrong: "shape" })).toBeNull();
    expect(readSessionsRows({ sessions: "not-an-array" })).toBeNull();
  });

  it("SC-5: readSessionsCache returns the full entry or null", () => {
    const qc = new QueryClient();
    expect(readSessionsCache(qc, "ws-1")).toBeNull();
    qc.setQueryData(["sessions", "ws-1"], { sessions: [ROW("a")], recovering: true, unknownFresh: 2 });
    expect(readSessionsCache(qc, "ws-1")).toEqual({
      sessions: [ROW("a")],
      recovering: true,
      unknownFresh: 2,
    });
  });
});
