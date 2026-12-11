# Worklog: the platform MCP entry's long-verb timeout

**Date:** 2026-12-11
**Session:** operator tool-surface sweep — compact timed out at the caller at exactly 60s while the server-side compaction landed (~60s in).
**Status:** Complete

## Objective

The post-#2258 tool-surface sweep found: every MCP tool works from pi sessions EXCEPT long-running verbs (compact) — which exceed the MCP client's 60s per-request default while the server-side budget (#2282's CompactCallBudget, 10m) keeps running. The caller times out; the compaction completes anyway.

## Key decision

Raise the platform entry's `timeout` to 660s (the compact budget + margin) rather than per-verb machinery: MCP's `timeout` is per-server, and the platform's verbs are either fast (a timeout is a ceiling, not a wait — unaffected) or legitimately long (compact's full summarization turn, call_with_model's real LLM turns).

## Tests

- `TestPlatformMCPEntryTimeout_Renders` — the mcp.json render carries 660.
- Live evidence in the session record: a compact landed server-side at ~60s in while the caller had timed out.

## Files

- `cmd/workspace-agentd/boot_harness.go` — platformAgentMCPServerEntry gains TimeoutMs 660_000.
- `pkg/agent/pi/configwriter_landed_test.go` — the render pin.
