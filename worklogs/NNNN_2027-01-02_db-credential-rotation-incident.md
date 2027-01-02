# 2027-01-02: API outage after an RDS credential rotation (incident notes + fix)

Story: tsk-tangible-lumber-snorts (owner order, P0, thread 149).

## Timeline (PT)

| Time | Event |
|---|---|
| 02:57 | The api pod starts. It reads `LLMSAFESPACES_DATABASE_PASSWORD` from its environment (the chart Secret's `postgres-password`). |
| 03:12 | The RDS-managed master secret (`rds!db-7203cbea…`) auto-rotates on its 7-day schedule. Postgres rejects the old password from then on; open sessions stay authenticated. |
| ≤04:12 | ESO (`refreshInterval: 1h`) syncs the new value into `llmsafespaces-credentials/postgres-password`. The running pod never reads it again. |
| 03:12+ | The trigger runner's new connections (the `*sql.DB` pool) already fail with `workspace_retrieval_failed … 28P01`. Nothing counts them. |
| ~07:41 | The pooled connections have aged out. Every new connection fails with `password authentication failed for user llmsafespaces_admin` (SQLSTATE 28P01). `/readyz` fails, and the Service has 0 endpoints. **API down.** |
| 07:41-08:53 | **Nothing alerts.** The prod chart runs with `monitoring.enabled: false`, there is no public ingress (so no external probe target), and no CloudWatch signal covered API readiness. |
| 08:53 | A manual `kubectl rollout restart` brings the API back. |

## Root cause

The password was read from env **at startup only**
(`helm/templates/api-deployment.yaml:85` → `config.applyEnvOverrides`) and
built into a keyword/value DSN once per pool. There were three pools, all
with the same flaw: the `*sql.DB` (`database.New`), the secrets pgxpool, and
the board pgxpool. A rotation therefore had a fuse as long as the oldest
pooled connection.

Contributing factors: ESO's 1h refresh (even a correct reader would have
lagged by up to an hour), and no readiness alert that reached the owner.

## Fix (this PR)

- **dbcred** (`api/internal/services/database/dbcred`): every new connection
  on all three pools reads the password from the mounted file
  (`LLMSAFESPACES_DATABASE_PASSWORD_FILE`; env stays as the fallback). On a
  28P01 the API re-reads the file and retries once after a bounded backoff
  (500 ms default, 5 s cap). The failure is logged at ERROR with the
  SQLSTATE, counted in `llmsafespaces_db_auth_failures_total{pool,sqlstate}` and in the heartbeat's `DbAuthFailures`, and the
  password never goes into a DSN, a log line, or an error.
  - pgxpool has no way to retry its own connect. Once a 28P01 has been seen
    (the connect tracer marks the source), `PoolBeforeConnect` checks the
    credential with a probe connection and the same single retry before
    handing pgxpool the freshest value.
- **Chart**: `postgres-password` is a read-only projected volume at
  `/var/run/secrets/llmsafespaces/db`. It is a directory mount, never
  `subPath`, because the kubelet doesn't refresh subPath mounts.
- **Alerting**: the API's readiness heartbeat (`api.readinessHeartbeat`)
  publishes `LLMSafeSpaces/API ApiReady` and `DbAuthFailures` to CloudWatch
  every minute. The aws-cdk alarm treats missing data as breaching, which
  makes it a dead-man's switch that pages the owner via the GuardDuty topic
  (#44) within about 3-4 minutes, including when the whole cluster is down.
  There are also in-chart PrometheusRules (`LLMSafeSpacesAPINotReady`,
  `LLMSafeSpacesDBAuthFailures`) for clusters that run Alertmanager.
- **Runbook**: `docs/runbooks/db-credential-rotation.md`, which also holds
  the exact ops-prod and aws-cdk diffs.

## The 28P01 alert (thread 149 addendum, 09:11 PT)

Any 28P01 on any API pool counts. The trigger/routine runner uses the
`*sql.DB` (`pool="sql"`). The count goes to Prometheus
(`LLMSafeSpacesDBAuthFailures`: > 0 in 5m, per pool) and to CloudWatch (the
heartbeat's `DbAuthFailures` delta; alarm Sum ≥ 1 in a 1-minute period,
which pages within about 2 minutes). On 2027-01-02 this would have fired at
03:12. The counter label is `pool` and not `component`, because `component`
is the alert-routing label these rules already set (`component: api`).
Pinned by `TestAuthFailureCounterIsAlertable` and the promtool scenario.
The db-init and migration Jobs are one-shot: a 28P01 there fails the Job
(and the Helm upgrade) loudly on its own.

## Why this alert path

- The ops-prod VictoriaMetrics/Alertmanager stack exists, but the chart's
  rules are off in prod (`monitoring.enabled: false`). Alertmanager's
  receivers are SOPS-encrypted with a "placeholders" note, and the stack dies
  with the cluster. It is a secondary path.
- There is no public endpoint: the ingress is deliberately disabled (policy
  question, owner-only), so a Route53 health check or an external synthetic
  probe has nothing to hit. Opening one to probe it is not ours to decide.
- The GuardDuty → SNS (CMK) → email path is the one the owner has confirmed
  receives mail (#44). Its key policy admits CloudWatch alarms named
  `llmsafespaces-gd-alerts-*`, so the new alarms use that prefix.
- A push heartbeat with missing data treated as breaching covers "not
  ready", "0 endpoints" (no replica passes `/readyz`) and "cluster gone"
  with one alarm and no new in-cluster component.

## Other components (re-checked on main @ a054c7305)

- `postgres-password` is referenced only by `api-deployment.yaml`,
  `db-init-job.yaml` and `migration-job.yaml`. The two Jobs are one-shot:
  each run reads the Secret fresh at pod start, so no change is needed.
- controller, frontend, mcp, relay-router, llm-relay-router and
  workspace-dns have no DB env or secretKeyRef (checked every
  `secretKeyRef` key in their templates).
- No Go binary other than the API opens its own connection:
  `pkg/secrets`, `pkg/board` and `pkg/workflows` stores take the API's
  pools. `cmd/migrate-kek` and `cmd/rotate-kek` are operator one-shot CLIs
  that take `--database-url`. `pkg/ocstorage` is sqlite. The SDK canary
  (`sdks/canary`) has no DB access and isn't deployed by the chart.
- Outside this repo: the chart's Grafana Postgres datasource uses
  `${PG_PASSWORD}` from the ops-side Grafana environment. It would go stale
  on a rotation the same way. That is a dashboard, not an outage, and is
  left to the cluster side.

## Verification

- Unit (`dbcred`): a fake Postgres wire server (pgproto3, cleartext auth)
  accepting one password. The next new connection uses a rewritten file; a
  28P01 is re-read and retried exactly once (the ERROR carries
  `sqlstate=28P01`, and no log line contains either password); a non-auth
  error is not retried; the backoff is bounded; the pgxpool path recovers
  within an acquire. Checked that the tests fail without the fix: with the
  file read and the retry both removed, 6 of 9 fail.
- Integration (`TestIntegrationDBCredentialRotation`, real Postgres 16 with
  scram-sha-256): the production constructors over a password file, then
  `ALTER ROLE … PASSWORD`. A new connection fails with 28P01 (this proves
  the server really checks the password), the file is rewritten, and the
  same `*sql.DB` and pgxpool connect with no restart. Passed locally
  against an initdb'd PG 16; CI runs it in the Board suite (PG) job, and
  the step fails unless the PASS line appears.
- Chart: render tests for the projected read-only mount (no subPath), the
  `_FILE` env and the env fallback, the heartbeat env, and the heartbeat
  refusing to render without cluster/region. promtool scenarios for both
  new rules (fire, silent when scaled to zero, clear). The full `./helm`
  suite passes.
- aws-cdk (the diff in the runbook): `npx jest` passed, 144 tests,
  including a new pin on the alarm's missing-data/owner-topic contract and
  on the namespace-conditioned `PutMetricData` grant.
