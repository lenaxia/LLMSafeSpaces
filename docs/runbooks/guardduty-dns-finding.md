# Runbook: tracing a GuardDuty DNS finding to a workspace and session

**Owner:** platform admin (on-call security)
**Needs:** the AWS admin role (reads the workspace DNS audit group), a cluster-admin kube context, and read access to the platform database for the session step.
**Background:** [Workspace DNS audit log](../operator/dns-audit.md)

GuardDuty DNS findings (`UnauthorizedAccess:EC2/MetadataDNSRebind`, `Trojan:EC2/PhishingDomainRequest!DNS`, `Backdoor:EC2/C&CActivity.B!DNS`, …) name a node, not a pod. Queries leave the cluster through CoreDNS or the node's masquerade. This runbook maps the finding's **(time, name)** to the workspace, its owner and, where possible, the session and tool call.

The DNS log shows what users browse. Use it only for this investigation, and record the finding id in the incident notes ([privacy](../operator/dns-audit.md#privacy-and-access)).

## 1. Read the finding

From the GuardDuty console or `aws guardduty get-findings`, take:

- **name:** `service.action.dnsRequestAction.domain` (e.g. an IMDS rebind name, `169.254.169.254` written under a wildcard-DNS zone such as nip.io, or `manhwahub.to`). Don't resolve the name to check it, from a workstation or the cluster: that is itself a lookup GuardDuty flags. Trace it through the audit log. Repo rule: no real wildcard-DNS name appears in a runbook, script, workflow or test (`repolint` "rebind names"); examples use the reserved `.invalid` TLD.
- **time:** `service.eventFirstSeen`, plus `eventLastSeen` and `count` if it repeated
- **node:** `resource.instanceDetails.instanceId`. A pod on that node, or CoreDNS on that node, made the query.

Optionally, confirm the upstream lookup in the Route 53 Resolver query log (`/aws/vendedlogs/llmsafespaces-route53-resolver-prod-vpc`). A `srcaddr` equal to a CoreDNS pod IP means the query went through CoreDNS.

## 2. Map (time, name) to the workspace

```bash
hack/dns-audit/trace-dns-finding.sh --name manhwahub.to --time 2027-01-02T20:41:07Z
```

The script runs a CloudWatch Logs Insights query over `/llmsafespaces/prod/workspace-dns`, from 15 minutes before the time to 2 minutes after. It prints:

- every matching query and answer (pod, pod IP, node, type, rcode, answer)
- one line per workspace: `workspace_id`, `owner_user`, first and last query time, query count

Subdomains match too. Widen the window with `--before 1h` if nothing matches: CoreDNS caching means the pod's query can precede the upstream lookup by up to the record TTL.

The same query by hand (Logs Insights console, group `/llmsafespaces/prod/workspace-dns`):

```
fields @timestamp, kind, workspace_id, owner_user, pod, pod_ip, node, qname, qtypes.0, rcode, answers.0
| filter qname like /(?i)(^|\.)manhwahub\.to\.?$/
| sort @timestamp asc
| limit 10000
```

What the result means:

- **One workspace.** That is the source.
- **Several workspaces.** Each one queried the name. Usually the node in the finding hosts one of their pods, or CoreDNS, at that time.
- **No record.** Check whether the finding predates the audit being enabled, or is older than 30 days. If neither, the query did not come from a workspace pod. It came from a system pod or the node itself: check the node's other pods in Hubble (`hubble observe --node <node> --protocol dns --since …` via port-forward, memory-limited) and CloudTrail for the instance.

## 3. Identify the owner and the candidate sessions

```bash
DATABASE_URL=postgres://… hack/dns-audit/trace-dns-finding.sh --name manhwahub.to --time 2027-01-02T20:41:07Z --sessions
```

For each workspace found, the script prints:

- the `workspaces` row (name, `user_id`, `org_id`, `deleted_at`)
- `session_index` rows whose life overlaps the window (created before its end, last message after its start), including soft-deleted ones
- `session_tombstones` for sessions deleted since the window started. A session deleted right after the query is itself a signal.

That is the candidate list. Narrow it to one session with step 4.

## 4. Pin the session and the tool call

**a. The agentd log for the window.** Pod logs are in Loki (port-forward Grafana, or query Loki directly):

```
{namespace="llmsafespaces", pod="<pod from step 2>"} |~ "(?i)session|turn|tool"
```

Set the time range to the window from step 2. Session ids in agentd and opencode log lines around the query time show which session was active.

**b. The transcript.** Open each candidate session and find the tool call whose time span contains the query time, for example a `bash` call running `curl`, `dig`, `pip install`, or a `webfetch`. The session transcript is authoritative. DNS queries happen inside tool calls, so the call with the matching time and a command or URL containing the name is the cause.

- **opencode sessions.** Through the pod's opencode API:

  ```bash
  WS=<workspace_id>; POD=<pod>; SID=<session_id>
  PW="$(kubectl -n llmsafespaces get secret "workspace-pw-$WS" -o jsonpath='{.data.password}' | base64 -d)"
  kubectl -n llmsafespaces port-forward "pod/$POD" 14096:4096 &
  curl -s -u "opencode:$PW" "http://127.0.0.1:14096/session/$SID/message" \
    | jq -r --arg n "manhwahub" '.[] | .parts[]? | select(.type=="tool")
        | select((.state.input|tostring|test($n;"i")) or (.state.output|tostring|test($n;"i")))
        | [.tool, (.state.time.start/1000|todate), (.state.input|tostring)] | @tsv'
  ```

- **pi sessions.** The transcript is the session's `.jsonl` under `/workspace/pi-sessions/` in the pod. Search it for the name:

  ```bash
  kubectl exec -n llmsafespaces <pod> -c workspace -- grep -il manhwahub -r /workspace/pi-sessions
  ```

- **Deleted sessions** have no transcript. The agentd log (4a) and the DNS records are the evidence.

## 5. Act and record

- **Accidental** (an agent following a link, a dependency's telemetry host): note it and close the finding with the workspace and session ids.
- **Probe or abuse** (IMDS rebind names, i.e. `169.254.169.254` or another internal address under a wildcard-DNS zone, repeated internal-range names, C&C domains): suspend the workspace (admin API), keep the PVC, and follow the abuse process with the owner from step 3.
- Record in the incident: finding id, name, time, workspace id, pod, owner, session id, the tool call, and the action taken.
- If step 2 found nothing and the audit was on, check the pipeline with `hack/dns-audit/e2e-verify.sh` ([Verify](../operator/dns-audit.md#verify)). A silent pipeline also raises the `llmsafespaces-workspace-dns-audit-silent` alarm.
