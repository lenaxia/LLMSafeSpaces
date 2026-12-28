import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { TURN_OUTCOMES, turnOutcome } from "./turnOutcome";

// The shared fixture (design 0081 §3B): the Go vocabulary's pin reads
// the same file, so the two sides cannot drift apart.
const fixture = JSON.parse(
  readFileSync(resolve(process.cwd(), "../pkg/session/testdata/turn_outcomes.json"), "utf8"),
) as { outcomes: Array<{ code: string; label: string; hint: string }> };

describe("turn outcome taxonomy", () => {
  it("matches the shared Go/TS fixture row for row", () => {
    const byCode = (a: { code: string }, b: { code: string }) => a.code.localeCompare(b.code);
    expect([...TURN_OUTCOMES].sort(byCode)).toEqual([...fixture.outcomes].sort(byCode));
  });

  it.each(fixture.outcomes)("$code renders its own label and recovery hint", (row) => {
    expect(turnOutcome(row.code)).toEqual(row);
  });

  it("an abort is never labeled a failure, and an empty completion never as a provider error", () => {
    expect(turnOutcome("aborted").label).not.toMatch(/failed/i);
    expect(turnOutcome("aborted_system").label).not.toMatch(/failed/i);
    expect(turnOutcome("empty_completion").label).not.toBe(turnOutcome("provider_error").label);
    // #2585: a hung provider reads as a timeout, never as the provider's refusal.
    expect(turnOutcome("provider_timeout").label).not.toBe(turnOutcome("provider_error").label);
  });

  it("an unknown code still renders as a failure, with no invented advice", () => {
    expect(turnOutcome("something_new")).toEqual({ code: "", label: "Turn failed", hint: "" });
  });

  it("a reaper-recovered turn (interrupted_awaiting_input, lost_input_recovered) points at the question card, never Retry", () => {
    const o = turnOutcome("interrupted_awaiting_input");
    expect(o.hint).toMatch(/answer the question/i);
    expect(o.hint).not.toMatch(/retry/i);
    expect(o.label).not.toMatch(/failed/i);
  });
});
