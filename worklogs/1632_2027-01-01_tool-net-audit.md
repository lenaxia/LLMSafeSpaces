# Worklog: agentd tool-call network audit

**Date:** 2027-01-01 (cluster-side thread 149, 2027-01-02 13:23 PT)
**Session:** Worker for `tsk-leisure-cyclone-sings` (P1, release blockers). Sibling of `tsk-olive-teapot-generates` (the workspace DNS audit). Worktree `/workspace/wt-tool-net`, branch `feat/agentd-tool-net-audit`, from origin/main `5f8f3e8f1`.
**Status:** Implemented and tested locally; PR open for review. The ops change (Vector route, Loki retention pin, Loki ingress policy) is specified for the cluster side and not applied here.

---

## Objective

Four prod GuardDuty DNS findings (Dec 27-30: `169.254.169.254.nip.io` rebind probes, `manhwahub.to`) could not be traced to a session, because no agent tool-call network activity was logged. Log one structured event per network-capable tool call (opencode and pi) to Loki, admin-only and kept for 30 days, with no URL paths or queries, bodies, headers or prompt text. It must be rate-limited and must never slow the tool call.

## Decisions

1. **Where to observe: the authority stream, not the harness adapters.** Both harnesses' tool calls cross `sessionstate.Authority` as the same ABI event: a tool part's terminal `PART_END`. One sibling consumer of `Authority.Stream` (the session notifier's pattern) covers opencode and pi with one implementation. It runs after the harness finished the call, and the authority's fanout never waits on a consumer, so the audit cannot delay a tool call. The cost is that frames missed across a slow-consumer reconnect are not replayed. That is acceptable for telemetry, and the drops are counted.
2. **Transport: stdout → the existing Vector DaemonSet.** Nothing new in agentd talks to Loki. The line is agentd's own JSON (not a zap line), so Vector can route it by prefix and ship it verbatim (`codec: text`), and LogQL `| json` yields the fields directly.
3. **Trust: only the `agentd` container.** In sidecar mode (production) the authority runs in the uid-2000 `agentd` container, whose stdout agent processes cannot write. The Vector condition admits only that container. In single-container mode the harness shares stdout with agentd and lines are forgeable; this is documented as opt-in.
4. **Redaction by structure.** Parsers return only `Destination{Host, Port}`. Hosts are validated (DNS labels or IP literals), and anything else is dropped rather than logged. The `Event` type has no field that could carry a path, query, body, header or text. Only URL- or host-named arguments are read, so prompts and queries are never scanned.
5. **Shell parsing: best-effort, with its limits documented.** The tokenizer handles quotes, pipes, chains, substitutions, `bash -c`, env prefixes and wrappers, and knows the option syntax of about 30 network clients, so `-H`/`-d`/`-o` values are never taken for hosts. `echo https://…` and `git commit -m "https://…"` are not network calls and are not logged. Interpreters are logged when an absolute URL appears in their arguments.
6. **Board task id** is read from the worker's spawn title (`"<short id> <story title>"`, board_spawner.go) at the `board-worker` spawn. It is stored in the existing `/exchange` worker registry, as an extra `task_short_id` key on the JSONL line (old lines still parse), so it survives restarts and crosses the sidecar/supervisor boundary. It is advisory because the file is agent-writable; the session id is the key.
7. **Bounds:** a 60 s dedupe per (session, host, port) with the folded count carried on the next line; a 20/s burst-100 token bucket per pod; a 512-line queue that drops rather than blocks; call-id dedupe for re-delivered terminal events.
8. **Admin-only:** Loki OSS has no label ACLs, and this Loki is single-tenant with auth off. Access is therefore controlled by reachability: no Ingress, no Grafana Loki datasource, and RBAC-gated port-forward. A new Loki ingress CNP keeps other in-cluster pods out. The tenant split is documented as the prerequisite if Loki is ever exposed to non-admins through Grafana.
9. **Retention:** the global default is already 720h. A `retention_stream` entry pins the audit stream at 720h so a later global change cannot alter it.

## Tests

- `pkg/agentd/toolnet`: per tool type (webfetch, websearch, MCP fetch in both naming styles, playwright navigate, a generic MCP tool with host+port or an endpoint, bash on both harnesses, argv shell) with planted secrets asserted absent from rendered lines; 50+ shell-parse cases (curl with flags and attached values, piped, chained, env-prefixed, wrapped, `bash -c`, substitutions, redirects, nc/socat/ssh/scp/rsync/git/dig/openssl/httpie/python/node, and the negative cases); dedupe, rate limit, bounded table; erroring, panicking, blocking and absent sinks.
- `cmd/workspace-agentd/tool_net_audit_test.go`: through the production opencode ABI translator and pi record parser into a real authority; running parts and re-delivered completions are not re-audited; a stuck or broken sink leaves a sibling consumer receiving every event; the registry's task id survives a restart and crosses processes.

## Limits carried forward

- Findings from before deployment cannot be traced with this audit.
- Network access from inside scripts, package managers and CLIs is visible only in the DNS audit.

## Review round 1 (PR #2832)

- **MCP shell tools under opencode naming** (`classify.go`): the shell check now matches the tool name or any `_`-separated suffix (`cmdrunner_bash`, `desktop_commander_execute_command`, `mcp__x__bash`). A suffix-matched tool without a `command`/`argv` argument falls through to the generic argument walk instead of returning "not network". Pinned by `TestClassify_MCPShellToolOpencodeNaming`.
- **Drop/resubscribe is now counted and tested** (`tool_net_audit.go`): `tool_net_audit.stream` on `/debug/vars` (`subscribes`, `stream_drops`, `subscribe_errors`). `TestToolNetAudit_ResubscribesAfterFanoutDrop` holds the first subscription undrained, so the authority's real backpressure drops it. It then asserts that the drop is counted, that the auditor resubscribes, and that a later webfetch is audited.

## Blockers

None in this repo. The ops change (Vector route, Loki `retention_stream` pin, Loki ingress CNP) in `docs/operator/tool-network-audit.md` is for the cluster side to apply.

## Next Steps

- Cluster side: apply the documented Vector/Loki diff, then confirm that `{app="agentd", stream="tool-net"}` receives lines after the next agentd rollout.
- Cluster side: alert on `tool_net_audit.stream.stream_drops` rising.

## Files Modified

- `pkg/agentd/toolnet/{classify,host,shell,clients,emitter}.go` and tests
- `cmd/workspace-agentd/tool_net_audit.go`, `tool_net_audit_test.go`, `board_workers.go`, `main.go`, `sidecar_mode.go`, `workflow_execute.go`
- `docs/operator/tool-network-audit.md`, `docs/operator/security.md`, `docs/operator/monitoring.md`, `mkdocs.yml`
- `CHANGELOG.md`

## Review round 2

- **A shell-named tool whose command has no network client still gets the generic walk** (`classify.go`): for example, `remote_run {"command":"ls","endpoint":"https://…"}` now logs the endpoint host. The walk still reads only URL- and host-named keys, never the command text. Pinned in `TestClassify_MCPShellToolOpencodeNaming`.
