# Worklog: pi tool-pane input preservation (the execution-end snapshot wipe)

**Date:** 2026-12-11
**Session:** operator — the user reported: "the frontend rendering for pi tool calls doesn't seem to fully work. Some bash commands don't show any command and only show output."
**Status:** Complete

## Objective

Root-cause and fix the live tool pane losing the COMMAND on pi tool calls.

## Root cause (verified against the event contract and reproduced by pin)

pi's tool-execution lifecycle events (`tool_execution_start`/`update`/`end`) mint **full-replacement part snapshots** in the live render — but pi's `tool_execution_end` does **NOT** repeat the call's arguments (the contract carries callId/toolName/result/isError/durationMs only; extensions.md's tool_execution_* table). The streamTranslator built every snapshot with `Input: ev.Args` — so at execution end, the input-less snapshot **wiped the command** the toolcall stream had established. The pane renders output-only: exactly the reported symptom. History reads were never affected (the file translation's inputs verified clean: 684 tool parts, zero empty, on a live transcript probe).

## The fix

The streamTranslator memoizes each call's arguments (`toolInputs`, toolCallId → args, recorded at toolcall_end and any args-bearing execution event) and falls back to the memo when an execution event carries none. All consumers share the fixed path: the Stream subscription translator AND the #2165 EventTranslator pump (per-session streamTranslators).

## Tests

- `TestToolExecutionEndPreservesInput` (the canonical flow: toolcall args → start → argless end; the final snapshot keeps the input) — born-red verified: removing the memo turns it RED with the symptom's own message.
- `TestToolcallEndThenArglessStart` (the mid-subscription mint path) — same.
- Full pkg/agent/pi suite green with the fix.
