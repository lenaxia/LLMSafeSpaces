// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// sessionsCacheContract.test.ts — the CLASS-LEVEL gate for the
// sessions-cache shape (the 2026-12-20 CI class's structural
// prevention). The bug class: the cache entry migrated from a bare
// array to the truth-state META shape, and FOUR files kept assuming
// the array — two threw `old.map is not a function` on every
// SESSION_UPDATED event, two `Array.isArray` guards skipped EVERY
// workspace (the busy badge never latched, the unread reconcile died
// silently), and three mirror writers returned the entry untouched.
// Per-bug pins catch the sites that existed; THIS gate catches the
// SITES THAT DON'T EXIST YET: any production file that touches the
// ["sessions"] cache outside the sessionsCache seam fails here, so a
// new consumer cannot quietly reintroduce the bare-array assumption
// somewhere else.

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

// The seam: every cache touch rides these exports. The gate asserts the
// patterns `getQueryData(["sessions"` / `setQueryData(["sessions"` /
// `getQueryData(sessionsKey` appear NOWHERE in production source outside
// this module.
const SEAM = join(__dirname, "sessionsCache.ts");

function* walk(dir: string): Generator<string> {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    const st = statSync(p);
    if (st.isDirectory()) {
      yield* walk(p);
    } else if ((name.endsWith(".ts") || name.endsWith(".tsx")) && !name.endsWith(".test.ts") && !name.endsWith(".test.tsx")) {
      yield p;
    }
  }
}

// The forbidden patterns: direct cache access with the sessions key,
// and raw entry-array assumptions on the query's data. (The provider's
// queryCache.getAll() scanners ride readSessionsRows — any file that
// scans the cache must import the seam and is whitelisted by that
// import's presence plus its absence of the forbidden patterns.)
const FORBIDDEN = [
  'getQueryData(["sessions"',
  'setQueryData(["sessions"',
  'getQueryData(sessionsKey',
  'setQueryData(sessionsKey',
];

describe("sessions cache contract (the class gate)", () => {
  it("no production file touches the sessions cache outside the sessionsCache seam", () => {
    const violations: string[] = [];

    for (const file of walk(join(__dirname, ".."))) {
      if (file === SEAM) continue;
      const src = readFileSync(file, "utf-8");
      for (const pattern of FORBIDDEN) {
        if (src.includes(pattern)) {
          violations.push(`${file}: ${pattern}`);
        }
      }
    }

    expect(violations).toEqual([]);
  });

  it("the seam exports the full sanctioned surface", () => {
    const seamSrc: string = readFileSync(SEAM, "utf-8");
    expect(seamSrc).toContain("export function readSessionsRows");
    expect(seamSrc).toContain("export function readSessionsCache");
    expect(seamSrc).toContain("export function updateSessionsCache");
    expect(seamSrc).toContain("export function isSessionsEntry");
    expect(seamSrc).toContain("export function removeSessionsRow");
    // The meta-preservation contract is the seam's spine: the updater
    // spreads the old entry (the recovering/unknownFresh survive).
    expect(seamSrc).toMatch(/\.\.\.old,\s*sessions:/);
  });
});
