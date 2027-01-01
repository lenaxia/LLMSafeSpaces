# Tool-call network audit

agentd records **one structured log line for each network-capable agent tool call**. It covers opencode and pi workspaces. The lines go to Loki through the cluster's existing log pipeline (Vector), on a dedicated stream:

```
{app="agentd", stream="tool-net"}
```

The audit exists so that a DNS or GuardDuty finding, such as a `169.254.169.254.nip.io` rebind probe or a lookup of an unexpected domain, can be traced to the workspace, session and board task whose tool call caused it. Before this audit, agent tool-call network activity was not logged anywhere (tsk-leisure-cyclone-sings). DNS queries at the resolver are covered separately by the workspace DNS audit (tsk-olive-teapot-generates). The two audits complement each other: DNS shows every name a workspace resolved, and this audit shows which tool call named it.

## What is logged

One JSON line per destination of each finished tool call (completed or failed):

```json
{"event":"agentd.tool_net","app":"agentd","stream":"tool-net",
 "ts_utc":"2027-01-02T21:23:00.000Z","ts_pt":"2027-01-02T13:23:00.000-08:00",
 "workspace_id":"e845e1d1","session":"amber-falcon-glides","harness_session_id":"ses_4a1…",
 "task_id":"tsk-leisure-cyclone-sings","tool":"bash","kind":"shell",
 "host":"169.254.169.254.nip.io","port":80,"result":"error","call_id":"call_…"}
```

| Field | Meaning |
|---|---|
| `ts_utc`, `ts_pt` | When the call finished (the harness event time), in UTC and in US Pacific (DST-aware). |
| `workspace_id` | The workspace (`WORKSPACE_ID`). |
| `session` | The session's phrase id. If the phrase replica has not resolved it yet, this is the harness id. |
| `harness_session_id` | The harness's own session id. This is the authoritative key. |
| `task_id` | The board task short id, set only when the session is a board worker. It comes from the worker's spawn title and is recorded in the `/exchange` worker registry. That file is agent-writable, so treat this field as advisory and key on the session. |
| `tool` | The tool name as the harness reported it (`webfetch`, `bash`, `playwright_browser_navigate`, …). |
| `kind` | `fetch` (a fetch, search or browser-navigation tool), `shell` (a shell command that ran a network client), or `url` (any other tool, MCP tools included, given a URL or host argument). |
| `host`, `port` | The destination host (a DNS name or IP literal) and port. The port is the explicit one, or the scheme's default. `host` is empty when the call was network-capable but no literal host could be read (for example `curl "$URL"`, or `websearch`, whose destination is the search provider). |
| `result` | `ok` or `error`: the tool call's own outcome. |
| `call_id` | The harness tool-call id. It groups the lines of a call that named several hosts. |
| `suppressed_since_last` | How many identical (session, host, port) lines the dedupe window folded since the previous line for that key. |

**Never logged:** URL paths, query strings and fragments; URL userinfo (credentials); request and response bodies; headers; tool output; and prompt or message text (including a search query or a fetch tool's `prompt` argument). This is enforced by structure, not by filtering. The parsers return only a validated host and port, and the event type has no field that could hold anything else. A candidate host that fails validation (spaces, `$`, braces, quotes, a path) is dropped, never logged raw. The tests plant secrets in every one of these places and assert that none of them reach a rendered line (`pkg/agentd/toolnet/classify_test.go`, `cmd/workspace-agentd/tool_net_audit_test.go`).

## What counts as network-capable

| Tool type | Examples | How the host is found |
|---|---|---|
| Fetch, search and browser tools | opencode `webfetch`, `websearch`; pi web tools; MCP `fetch_fetch`, `playwright_browser_navigate` | The `url` (and similar) argument. Search tools are logged with an empty host. |
| MCP and other tools with a URL or host argument | any tool given `url`, `endpoint`, `href`, `host` + `port`, … | Only those argument names are read. Free-text arguments (prompts, queries, bodies) are never scanned. |
| Shell tools (`bash` on both harnesses, and MCP shell tools under every naming form: `<server>_bash`, `<server>__bash`, `mcp__<server>__run_command`, …; the tool name or any `_`-separated suffix of it is a known shell tool name and a `command`/`argv` argument is present) | `curl`, `wget`, `nc`/`ncat`, `socat`, `telnet`, `ssh`/`scp`/`sftp`/`rsync`, `git clone/fetch/pull/push/ls-remote`, `dig`/`nslookup`/`host`, `ping`/`traceroute`/`mtr`, `nmap`, `openssl s_client`, httpie/`xh`, `aria2c`, `lynx`, `grpcurl`, `websocat`; `python`/`node`/… when an absolute URL appears in their arguments | A best-effort parse of the command text (see below). |

### Shell-command parsing and its limits

The parser tokenizes the command like a shell does: quotes, escapes, pipes, `;`, `&&`, `||`, `&`, redirections, and comments. It recurses into `$(…)`, backticks, `bash -c "…"` and `eval`. It skips leading `VAR=value` assignments and wrappers (`sudo`, `env`, `timeout`, `nohup`, `xargs`, `time`, `nice`, `proxychains`, …). For each recognized client it separates option values from positional arguments, so `-H 'Authorization: …'`, `-d …` and `-o out.json` are never mistaken for hosts.

It cannot see:

- **Hosts held in variables or command output**: `curl $URL`, `curl "$(cat host)"`. The call is still logged, with an empty `host`.
- **Network access inside what the command starts**: scripts (`./fetch.sh`), compiled programs, package managers (`pip install`, `npm ci`, `go get`), and CLIs with built-in endpoints (`gh`, `aws`, `kubectl`, `docker pull`). These are not logged by this audit. The DNS audit sees their lookups.
- **Aliases, shell functions, and hosts built by concatenation or encoding** (base64, `printf`).
- **Scheme-less hosts ending in a file-like suffix** (`curl example.zip`). With a scheme (`https://example.zip`) they are extracted.
- **Commands that only mention a URL** (`echo https://…`, `git commit -m "see https://…"`). These are not network calls, so they are deliberately not logged. The exception is an interpreter (`python3 -c "…https://…"`), which is logged whenever its arguments contain an absolute URL.

An empty-host line for a network client is itself a useful signal: something ran `curl`/`nc`/… against a destination the command text did not name.

## Bounds: it never slows a tool call

- **Off the tool-call path.** The audit is a sibling consumer of the session-state authority's event stream, the same seam as the session notifier. It reads a tool call's terminal event after the harness has already finished the call. The authority fans out without waiting: a slow consumer is disconnected, not waited for.
- **Never blocks.** Lines go through a bounded queue (512) to a writer goroutine. When the queue is full, the line is dropped and counted. A failing, blocking or panicking sink costs audit lines, never latency (`TestEmitter_FailingSinkNeverAffectsTheCaller`, `TestToolNetAudit_FailingSinkDoesNotAffectToolCalls`).
- **Dedupe.** Identical (session, host, port) lines are folded for 60 s. The next line for that key carries `suppressed_since_last`. The dedupe table holds at most 4,096 keys.
- **Rate limit.** At most 20 lines per second per pod, in bursts of up to 100. A re-delivered terminal event is audited once.
- **Best-effort.** Events missed while the consumer is reconnecting are not replayed. The counters on `/debug/vars` under `tool_net_audit.stats` (`emitted`, `deduped`, `rate_limited`, `queue_drops`, `sink_errors`) show what the audit dropped sink-side; `tool_net_audit.stream` (`subscribes`, `stream_drops`, `subscribe_errors`) shows stream-side gaps: each `stream_drops` tick is a slow-consumer drop by the authority (the audit resubscribes after 500 ms, and calls that finished in the gap are not logged). Alert on `stream_drops` rising, or on `subscribes` staying flat while `emitted` stops.
- **Switch.** `AGENTD_TOOL_NET_AUDIT=off` disables it. It is on by default.

## The pipeline, retention and access (ops change)

agentd writes the lines to **stdout** of the process that runs the session-state authority: the `agentd` sidecar container in sidecar mode (production), or the `workspace` container in single-container mode. They reach Loki through the existing Vector DaemonSet → Loki single-binary pipeline. Apply the following to `llmsafespaces-ops-prod`.

### 1. Vector: route the lines to their own stream

`kubernetes/apps/monitoring/vector/app/helm-release.yaml`, under `values.customConfig`:

```yaml
      transforms:
        pod_info:
          # (unchanged)
        # tsk-leisure-cyclone-sings: agentd's tool-call network audit gets
        # its own Loki stream. Only the agentd sidecar container is trusted
        # (uid 2000; agent processes cannot write its stdout).
        tool_net_route:
          type: route
          inputs: [pod_info]
          route:
            tool_net: '.container == "agentd" && starts_with(string(.message) ?? "", "{\"event\":\"agentd.tool_net\"")'
      sinks:
        loki:
          # (unchanged, except its input: the audit lines leave the general stream)
          inputs: [tool_net_route._unmatched]
        loki_tool_net:
          type: loki
          inputs: [tool_net_route.tool_net]
          endpoint: http://loki.monitoring.svc.cluster.local:3100
          # The line is agentd's JSON verbatim, so `| json` in LogQL
          # yields the audit fields directly.
          encoding:
            codec: text
          labels:
            app: agentd
            stream: tool-net
            namespace: '{{ `{{ namespace }}` }}'
            pod: '{{ `{{ pod }}` }}'
          out_of_order_action: accept
```

The condition only admits lines from the `agentd` container. In single-container mode, agentd and the harness share the `workspace` container's stdout, where an agent could forge lines. A single-container cluster that still wants the stream can add `|| .container == "workspace"` to the condition, but must treat those lines as forgeable. Production runs in sidecar mode.

### 2. Loki: pin 30-day retention on the stream

`kubernetes/apps/monitoring/loki/app/helm-release.yaml`, under `values.loki.limits_config`:

```yaml
        retention_period: 720h  # 30d (unchanged)
        # tsk-leisure-cyclone-sings: the tool-call network audit keeps
        # exactly 30 days, whatever the global default becomes.
        retention_stream:
          - selector: '{app="agentd", stream="tool-net"}'
            priority: 1
            period: 720h
```

Retention already runs (`compactor.retention_enabled: true`). The stream is small: a line is about 450 bytes, and the rate limit caps a pod at 20 lines per second.

### 3. Access: admin-only

Loki OSS has no per-label access control (label-based access control is a Grafana Enterprise/Cloud feature), and this Loki runs single-tenant with `auth_enabled: false`. Access is therefore controlled by who can reach Loki at all. Today that is already admin-only:

- Loki is a ClusterIP Service with the gateway disabled. It has no Ingress and no Grafana Loki datasource. The only Grafana is the vm-stack one, with admin login only and anonymous access off.
- Queries go through `kubectl -n monitoring port-forward svc/loki 3100:3100`. That requires `create` on `pods/portforward` in `monitoring`, which only cluster admins hold (EKS access entries). To verify for any principal: `kubectl auth can-i create pods/portforward -n monitoring --as=<principal>` must answer `no` for everyone except admins.
- Workspace pods cannot reach Loki: the chart's workspace egress policy allows DNS, the API and public addresses only.

Add one ingress lock so that no other in-cluster pod can query Loki either. This is new: `kubernetes/apps/monitoring/loki/app/networkpolicy.yaml`, listed in that directory's `kustomization.yaml`:

```yaml
---
# tsk-leisure-cyclone-sings: Loki holds the admin-only tool-call network
# audit. Only the monitoring namespace (Vector ingest, vmagent scrape,
# Grafana) reaches it; kubelet probes arrive as the host entity.
# kubectl port-forward enters the pod's network namespace directly and
# is gated by RBAC (pods/portforward), not by this policy.
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: loki-ingress-admin-only
  namespace: monitoring
spec:
  endpointSelector:
    matchLabels:
      app.kubernetes.io/name: loki
  ingress:
    - fromEndpoints:
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: monitoring
      toPorts:
        - ports:
            - port: "3100"
              protocol: TCP
            - port: "9095"
              protocol: TCP
    - fromEntities:
        - host
```

If Loki is ever exposed through a Grafana datasource that non-admins can use, the audit stream must first move to its own tenant: set `auth_enabled: true`, use Vector `tenant_id: security-audit` on `loki_tool_net` and `tenant_id: fake` on the general sink (the tenant that auth-disabled Loki has been writing to), and create a datasource only for the admin organization. Grafana OSS cannot restrict a single datasource to admins.

## Incident response: tracing a DNS or GuardDuty finding to a session

GuardDuty DNS findings (for example `Recon:EC2/DNSDataExfiltration`, `Trojan:EC2/DNSDataExfiltration`, `UnauthorizedAccess:EC2/MetadataDNSRebind`, `Impact:EC2/SuspiciousDomainRequest.Reputation`) name the **domain** and the **node** (EC2 instance). They do not name the pod, and never the session. To trace one:

1. **Take the domain and the time window** from the finding (`service.action.dnsRequestAction.domain`, and `service.eventFirstSeen`/`eventLastSeen`). Widen the window by about 15 minutes on each side: resolver caching can move a lookup away from the tool call.

2. **Query the audit stream** (as a cluster admin):

    ```bash
    kubectl -n monitoring port-forward svc/loki 3100:3100 &
    curl -sG http://localhost:3100/loki/api/v1/query_range \
      --data-urlencode 'query={app="agentd", stream="tool-net"} | json | host=~"(.*\\.)?manhwahub\\.to"' \
      --data-urlencode 'start=2026-12-27T00:00:00Z' \
      --data-urlencode 'end=2026-12-31T00:00:00Z' \
      --data-urlencode 'limit=5000' \
      | jq -r '.data.result[].values[][1]' \
      | jq -c '{ts_pt, workspace_id, session, task_id, tool, kind, host, port, result}'
    ```

    In Grafana Explore or `logcli`, use the same LogQL:

    ```logql
    {app="agentd", stream="tool-net"} | json | host=~"(.*\\.)?manhwahub\\.to"
    ```

    For metadata-rebind probes, match the embedded address and the rebind services:

    ```logql
    {app="agentd", stream="tool-net"} | json | host=~".*169[.-]254[.-]169[.-]254.*|.*\\.(nip|sslip|xip)\\.io"
    ```

3. **Read the hit.** `workspace_id` + `session` is the session. Open it in the UI by its phrase, or use `session_metadata` and `get_session_messages` to see the turn. `task_id` is the board task if the session was a board worker. `harness_session_id` is the harness's own id, useful if the phrase was unresolved. `tool` and `kind` say how the call was made, and `result` says whether it succeeded.

4. **No hit?** The host was not literal in the call (a variable, a script, a package manager, a CLI), or the lookup did not come from an agent tool call. Next steps:
    - List the network calls that had no readable host in the window, narrowed to the workspaces on the node: `{app="agentd", stream="tool-net"} | json | host="" | workspace_id="<id>"`.
    - Check the workspace DNS audit (tsk-olive-teapot-generates) for the pod that resolved the name.
    - To map the node to its workspace pods at the time: `{namespace="<workspace namespace>"} |= "<instance private DNS name>"`, or the controller's pod-scheduling logs.

5. **Record** the finding, the query, and the session/task it traced to in the incident ticket. Lines are kept for 30 days, so export them to the ticket if the case may outlive that.

Findings from before the audit was deployed (including the 2026-12-27 to 2026-12-30 findings that motivated it) cannot be traced with it. The stream starts at the agentd release that ships this change.

## Related

- [Security hardening](security.md)
- [Monitoring](monitoring.md) (log aggregation)
- Code: `pkg/agentd/toolnet` (classification, shell parsing, emitter), `cmd/workspace-agentd/tool_net_audit.go` (the authority-stream consumer)
