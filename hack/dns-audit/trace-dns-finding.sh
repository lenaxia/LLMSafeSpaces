#!/usr/bin/env bash
# Copyright (C) 2027 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# trace-dns-finding.sh — map a DNS name seen at a time T (a GuardDuty DNS
# finding, a Route 53 Resolver query log line) to the workspace, pod and,
# where the database is reachable, the candidate sessions that made it.
#
# Platform admins only: it reads the workspace DNS audit log group
# (docs/operator/dns-audit.md#privacy) and, with --sessions, the platform
# database. Runbook: docs/runbooks/guardduty-dns-finding.md.
#
# Usage:
#   hack/dns-audit/trace-dns-finding.sh --name manhwahub.to --time 2027-01-02T20:41:07Z
#       [--before 15m] [--after 2m] [--sessions]
#       [--region us-west-2] [--group /llmsafespaces/prod/workspace-dns]
#
#   --name      the queried name. Subdomains match too (x.manhwahub.to).
#   --time      the finding's time (eventFirstSeen / the resolver log's
#               query_timestamp), any format `date -d` accepts.
#   --before    look back this far from --time (default 15m; h/m/s units,
#               combinable: 1h30m). CoreDNS
#               caches answers (cache 30 + the record TTL), so the pod's
#               query that caused the upstream lookup can precede it, and
#               later pod queries may never reach the resolver at all.
#   --after     look forward this far (default 2m).
#   --sessions  also list the workspace's sessions active in the window
#               (needs DATABASE_URL and psql).
#
# Output: every matching record (TSV), then one line per workspace with
# its first/last query time and count, then (with --sessions) candidate
# sessions per workspace.
set -euo pipefail

NAME="" TIME="" BEFORE="15m" AFTER="2m" SESSIONS=0
REGION="${AWS_REGION:-us-west-2}"
GROUP="${DNS_AUDIT_LOG_GROUP:-/llmsafespaces/prod/workspace-dns}"
POLL_SECS="${DNS_AUDIT_POLL_SECS:-2}"

die() { echo "trace-dns-finding: $*" >&2; exit 2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --name) NAME="${2:-}"; shift 2 ;;
    --time) TIME="${2:-}"; shift 2 ;;
    --before) BEFORE="${2:-}"; shift 2 ;;
    --after) AFTER="${2:-}"; shift 2 ;;
    --region) REGION="${2:-}"; shift 2 ;;
    --group) GROUP="${2:-}"; shift 2 ;;
    --sessions) SESSIONS=1; shift ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//;$d'; exit 0 ;;
    *) die "unknown argument: $1" ;;
  esac
done
[ -n "$NAME" ] || die "--name is required"
[ -n "$TIME" ] || die "--time is required"
for bin in aws jq date; do command -v "$bin" >/dev/null || die "$bin not on PATH"; done

# 15m / 90s / 2h / 1h30m / 600 (seconds) -> seconds. Prints nothing for
# anything else; the caller refuses an empty result.
to_secs() {
  local d="$1" total=0 n u
  [[ "$d" =~ ^[0-9]+$ ]] && { echo $(( 10#$d )); return; }
  [[ "$d" =~ ^([0-9]+[hms])+$ ]] || return 0
  while [[ "$d" =~ ^([0-9]+)([hms])(.*)$ ]]; do
    n=$(( 10#${BASH_REMATCH[1]} )) u="${BASH_REMATCH[2]}" d="${BASH_REMATCH[3]}"
    case "$u" in
      h) total=$(( total + n * 3600 )) ;;
      m) total=$(( total + n * 60 )) ;;
      s) total=$(( total + n )) ;;
    esac
  done
  echo "$total"
}

# Names are DNS labels: letters, digits, '-', '_', '.'. Anything else is
# refused so it can never reach the query string unescaped.
NAME="${NAME%.}"
case "$NAME" in
  *[!A-Za-z0-9._-]*) die "--name must be a DNS name (letters, digits, - _ .)" ;;
esac
NAME_LC="$(printf '%s' "$NAME" | tr '[:upper:]' '[:lower:]')"
NAME_RE="$(printf '%s' "$NAME_LC" | sed 's/\./\\./g')"

T="$(date -u -d "$TIME" +%s)" || die "cannot parse --time: $TIME"
BEFORE_S="$(to_secs "$BEFORE")"; [ -n "$BEFORE_S" ] || die "bad --before duration: $BEFORE (e.g. 15m, 1h30m, 90s)"
AFTER_S="$(to_secs "$AFTER")"; [ -n "$AFTER_S" ] || die "bad --after duration: $AFTER (e.g. 2m, 1h30m, 90s)"
START=$(( T - BEFORE_S ))
END=$(( T + AFTER_S ))
iso() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

# qname is the fully qualified name with the trailing dot, lowercased by
# the resolver path only if the client sent it that way, so match
# case-insensitively.
QUERY="fields @timestamp, kind, workspace_id, owner_user, pod, pod_ip, node, qname, qtypes.0, rcode, answers.0, resolver
| filter qname like /(?i)(^|\\.)${NAME_RE}\\.?\$/
| sort @timestamp asc
| limit 10000"

echo "# window $(iso "$START") .. $(iso "$END")  group $GROUP  name $NAME_LC" >&2
QID="$(aws logs start-query --region "$REGION" --log-group-name "$GROUP" \
  --start-time "$START" --end-time "$END" --query-string "$QUERY" \
  --output json | jq -r '.queryId')"
[ -n "$QID" ] && [ "$QID" != "null" ] || die "start-query returned no queryId"

RESULT=""
for _ in $(seq 1 150); do
  RESULT="$(aws logs get-query-results --region "$REGION" --query-id "$QID" --output json)"
  STATUS="$(printf '%s' "$RESULT" | jq -r '.status')"
  case "$STATUS" in
    Complete) break ;;
    Failed|Cancelled|Timeout|Unknown) die "query $QID ended $STATUS" ;;
  esac
  sleep "$POLL_SECS"
done
[ "$STATUS" = "Complete" ] || die "query $QID did not complete"

ROWS="$(printf '%s' "$RESULT" | jq -c '[.results[] | map({(.field): .value}) | add]')"
COUNT="$(printf '%s' "$ROWS" | jq 'length')"
if [ "$COUNT" -eq 0 ]; then
  echo "no workspace DNS record for $NAME_LC in $(iso "$START") .. $(iso "$END")"
  echo "(not from a workspace pod, outside the window, older than the 30-day retention, or before the audit was enabled)"
  exit 1
fi

echo "## records"
printf 'timestamp\tkind\tworkspace_id\tpod\tpod_ip\tnode\tqname\tqtype\trcode\tanswer\n'
printf '%s' "$ROWS" | jq -r '.[] | [."@timestamp", .kind, .workspace_id, .pod, .pod_ip, .node, .qname, ."qtypes.0", .rcode, ."answers.0"] | map(. // "-") | @tsv'

echo "## workspaces"
printf 'workspace_id\towner_user\tfirst\tlast\tqueries\n'
printf '%s' "$ROWS" | jq -r 'group_by(.workspace_id)[] |
  [.[0].workspace_id, (.[0].owner_user // "-"), (map(."@timestamp") | min), (map(."@timestamp") | max),
   (map(select(.kind == "query")) | length | tostring)] | @tsv'

[ "$SESSIONS" -eq 1 ] || exit 0
command -v psql >/dev/null || die "--sessions needs psql"
[ -n "${DATABASE_URL:-}" ] || die "--sessions needs DATABASE_URL"

echo "## candidate sessions (active in the window; confirm in the transcript, see the runbook)"
printf '%s' "$ROWS" | jq -r '[.[].workspace_id] | unique[]' | while read -r WS; do
  case "$WS" in *[!A-Za-z0-9-]*) echo "skip malformed workspace id: $WS" >&2; continue ;; esac
  psql "$DATABASE_URL" -X -q -A -F $'\t' -v ON_ERROR_STOP=1 \
    -v ws="$WS" -v t0="$(iso "$START")" -v t1="$(iso "$END")" <<'SQL'
\echo '# workspace' :'ws'
SELECT 'workspace' AS row, w.id::text, w.name, w.user_id, coalesce(w.org_id::text, '-'), coalesce(w.deleted_at::text, '-')
  FROM workspaces w WHERE w.id::text = :'ws';
SELECT 'session' AS row, s.session_id, coalesce(s.parent_session_id, '-') AS parent,
       s.created_at, coalesce(s.last_message_at::text, '-') AS last_message_at,
       CASE WHEN s.deleted_at IS NOT NULL THEN 'deleted' ELSE 'live' END AS state,
       coalesce(s.title, '')
  FROM session_index s
 WHERE s.workspace_id = :'ws'
   AND s.created_at <= :'t1'::timestamptz
   AND coalesce(s.last_message_at, s.updated_at) >= :'t0'::timestamptz
 ORDER BY coalesce(s.last_message_at, s.updated_at) DESC;
SELECT 'tombstone' AS row, t.session_id, t.short_id, t.deleted_at
  FROM session_tombstones t
 WHERE t.workspace_id = :'ws' AND t.deleted_at >= :'t0'::timestamptz
 ORDER BY t.deleted_at;
SQL
done
