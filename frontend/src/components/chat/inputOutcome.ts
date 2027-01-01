import { ApiClientError } from "../../api/client";
import type { InputReplyResult } from "../../api/types";

export const ALREADY_ANSWERED_NOTICE = "Already answered — nothing new was sent.";

/** True when the server says the reply was a duplicate (200 already_answered). */
export function isAlreadyAnswered(result: InputReplyResult | undefined | void): boolean {
  return !!result && result.status === "already_answered";
}

/**
 * The notice for a reply or dismiss error that means the ask is over, so
 * the card must close instead of staying on screen with no way out: a 404
 * (nothing is pending for this ask any more) or a 409 whose code is
 * "dismissed". Any other error (network, 503, the agentd-unreachable 409)
 * is retryable and returns null — the card stays with the error inline.
 */
export function closedAskNotice(e: unknown, noun: "question" | "request"): string | null {
  if (!(e instanceof ApiClientError)) return null;
  if (e.status === 404) return `This ${noun} is no longer pending.`;
  if (e.status === 409 && e.body?.code === "dismissed") return `This ${noun} was already dismissed.`;
  return null;
}
