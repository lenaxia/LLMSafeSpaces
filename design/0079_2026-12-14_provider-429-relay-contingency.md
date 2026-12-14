# Design 0079 — Provider-429 relay contingency: pre-stream-only relay retry (DESIGN NOTE ONLY — not implemented)

**Date:** 2026-12-14
**Status:** NOTE-ONLY — requires owner sign-off before any implementation; explicitly OUT of scope for tsk-regal-rodeo-pricks (owner directive 2026-12-13: "Relay contingency documented as design note only").
**Origin:** the 2026-12-13 provider-exhaustion incident (a gateway 429 surfacing as a completed-EMPTY turn) and the charter's contingency clause; the harness-bridge first line of defense shipped in PR #2314 (merged `91df76b34`), the admission-budget fix-forward on `fix/provider-429-admission-budget`.

## 1. What the contingency is

A RELAY-side retry for provider 429s, valid ONLY in the pre-stream window: the relay (the LLM gateway front door) sees the upstream 429 status code BEFORE any response body bytes have been forwarded to the caller. In that window alone a relay-side retry of the SAME request is safe:

- No bytes have reached the caller — a re-issue cannot duplicate anything the caller already observed.
- No stream state exists to corrupt; the caller is still synchronously awaiting a response.
- The caller-visible latency is bounded by the relay's own retry budget, and a relay-level `Retry-After`-honoring wait would need the same bounded policy the bridge module already implements (`pkg/agent/provider429.go`: exact instructed wait capped by `MaxWait`, bounded exponential backoff otherwise, default 5 attempts, quota-class fail-fast).

## 2. Why it is NOT the default (and was NOT implemented in this story)

- **Post-stream 429s make a relay retry a duplicate-user-message replay.** Once response bytes (or SSE events) have been forwarded, the caller's transcript already holds the turn's opening frame; re-issuing the request produces a second turn for one user message — the exact forbidden shape (charter deliverable 4: no duplicate user-message replay; the #2293 duplicate-delivery class). Detecting "first byte forwarded" reliably across the relay's proxies is the hard, risky part.
- **The first line of defense already lives at the bridge** (PR #2314): both harness legs wait out retryable 429s with the SAME request re-issued, notice per retry, quota fail-fast, exhaustion to a structured failed turn — and the admission budget covers the instructed waits (the fix-forward). The platform safety net (failed-turn surfacing, empty-turn breaker, model health probe — the sibling story, 0.44.44) holds behind it.
- **Observability inverts at the relay:** a relay-side retry is invisible to the session transcript unless the relay re-emits notice parts — new wire surface, new contract. The bridge-side loop's notice part is already pinned and visible.

## 3. Shape IF the owner ever signs off

1. Trigger: upstream 429 on the model-call path with `Retry-After` (or the gateway's verbatim interval text) received while ZERO response bytes have been written to the caller.
2. Policy: reuse `agent.Provider429Policy` semantics verbatim (one implementation of the class table — no second classifier); waits capped; quota classes fail through immediately.
3. Bound: relay budget ≤ the bridge's own budget (the relay must never retry MORE times than the bridge would have; otherwise the two loops multiply: bridge 5 × relay N turns into N×5 waits).
4. Telemetry: one structured retry-notice event per relay attempt, surfaced through the existing usagestream lane (#2118) — never synthetic harness state (the anti-#2040 rule).
5. Kill switch: env-gated, default OFF.

## 4. Decision requested from the owner

None NOW. This note exists so the class is documented: IF the bridge loop is ever insufficient (e.g. non-harness direct API callers of the relay), this is the shape to sign off — pre-stream 429s only, policy reuse, relay budget ≤ bridge budget, default OFF.
