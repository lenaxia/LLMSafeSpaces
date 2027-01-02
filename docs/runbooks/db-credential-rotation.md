# Runbook: DB credential rotation

**Owner:** platform operator
**Scope:** the API's Postgres password when it changes underneath a running
pod: the RDS-managed master secret auto-rotating (prod: every 7 days), a
manual `ALTER ROLE … PASSWORD`, or an operator re-keying the chart Secret.
**Origin:** the 2027-01-02 outage. The API read the password from its
environment once at startup, so after the 03:12 PT rotation it kept using
the retired value. Pooled connections lasted until ~07:41, after which every
new connection failed with SQLSTATE 28P01, `/readyz` failed, and the Service
had 0 endpoints until a manual rollout restart at 08:53. Nothing alerted.
See `worklogs/NNNN_2027-01-02_db-credential-rotation-incident.md`.

## How the API handles a rotation

1. RDS rotates the secret in Secrets Manager. Postgres rejects the old
   password from then on. Connections that are already open stay
   authenticated, so nothing breaks yet.
2. ESO syncs the new value into `llmsafespaces-credentials/postgres-password`
   at its next refresh (`refreshInterval` on the ExternalSecret: 1h at the
   time of the incident; the ops-prod change below sets 5m).
3. The kubelet refreshes the api pod's mounted copy at
   `/var/run/secrets/llmsafespaces/db/postgres-password` within about 1-2
   minutes. This is a projected Secret volume mounted as a directory. It is
   never a `subPath` mount, because the kubelet does not refresh those.
4. Every **new** database connection reads the password from that file
   (`LLMSAFESPACES_DATABASE_PASSWORD_FILE`; the code is
   `api/internal/services/database/dbcred`). This covers all three pools:
   the `*sql.DB` behind `/readyz` and most handlers, and the secrets and
   board pgxpools. No restart is needed.
5. If a new connection is refused with **28P01** (between steps 1 and 3):
   - the API logs `database authentication failed` at ERROR with
     `sqlstate=28P01`, `db_user`, `db_host` and `password_source` (the
     password is never logged);
   - it increments `llmsafespaces_db_auth_failures_total{pool,sqlstate="28P01"}`, where `pool` is `sql` (the `*sql.DB`: `/readyz`, handlers, the trigger/routine runner), `secrets` or `board`;
   - it waits a bounded backoff (default 500 ms, capped at 5 s), re-reads
     the file, and retries once. On the pgxpool pools, the retry happens in
     the next connection's `BeforeConnect`, which checks the credential with
     a probe connection before pgxpool uses it.
6. `LLMSAFESPACES_DATABASE_PASSWORD` (env) is only a fallback: for dev and
   local deployments with no file, and for a moment when the file can't be
   read (logged at WARN with the path).

So the worst-case outage for *new* connections is now the ESO refresh plus
the kubelet sync, instead of "until someone restarts the pod". The Reloader
annotation (ops-prod #70) also rolls the Deployment when the Secret changes.
That is a second safeguard; correctness no longer depends on it.

## Alerts

| Alert | Where | Fires when | Reaches |
|---|---|---|---|
| `llmsafespaces-gd-alerts-api-not-ready` | CloudWatch (aws-cdk MonitoringStack) | `Maximum(LLMSafeSpaces/API ApiReady{Cluster})` < 1 for 2 of 3 one-minute periods; **missing data counts as breaching** (pod, node or cluster gone, IRSA broken) | the owner by email, via the GuardDuty alerts topic (#44) and the alerts topic |
| `llmsafespaces-gd-alerts-api-db-auth-failures` | CloudWatch | `Sum(DbAuthFailures)` ≥ 1 in a minute: any 28P01 on any pool. This would have paged at 03:12 on 2027-01-02, when the trigger runner's connections first failed, 4.5 hours before `/readyz` went red | same |
| `LLMSafeSpacesAPINotReady` | chart PrometheusRule (`monitoring.enabled`) | 0 available api replicas while more than 0 are wanted, for 2m | wherever Alertmanager routes |
| `LLMSafeSpacesDBAuthFailures` | chart PrometheusRule | any 28P01 in the last 5m, per `pool` | wherever Alertmanager routes |

The CloudWatch metrics come from the API's readiness heartbeat
(`api.readinessHeartbeat`). Every replica GETs its own `/readyz`, the same
check the kubelet's readiness probe runs, once a minute and publishes
`ApiReady` (1 or 0) plus the `DbAuthFailures` delta. Time to page: about
2-3 minutes to ALARM, plus CloudWatch evaluation and SNS email, which is
within 5 minutes. It doesn't depend on anything inside the cluster being
healthy, which is why it is the path that pages the owner.

## Verify (after a rotation, or to confirm the wiring)

No command below prints the password.

```sh
NS=llmsafespaces
# ESO picked up the new value (the time of the last sync):
kubectl -n $NS get externalsecret llmsafespaces-credentials \
  -o jsonpath='{.status.refreshTime}{"\n"}{.status.conditions[?(@.type=="Ready")].status}{"\n"}'
# The api pod reads the file and not only the env:
kubectl -n $NS get deploy llmsafespaces-api -o json \
  | jq '.spec.template.spec.containers[] | select(.name=="api") | .env[] | select(.name|test("DATABASE_PASSWORD"))'
# Readiness and recent auth failures:
kubectl -n $NS get endpoints llmsafespaces-api
kubectl -n $NS logs deploy/llmsafespaces-api --since=30m | grep '"sqlstate":"28P01"' | tail
# The heartbeat reaches CloudWatch (expect 1s):
aws cloudwatch get-metric-statistics --namespace LLMSafeSpaces/API --metric-name ApiReady \
  --dimensions Name=Cluster,Value=llmsafespaces --statistics Maximum --period 60 \
  --start-time "$(date -u -d '-10 min' +%FT%TZ)" --end-time "$(date -u +%FT%TZ)"
```

To check that the mounted file matches the Secret without revealing either,
compare hashes. The api image is distroless, so use an ephemeral container:

```sh
POD=$(kubectl -n $NS get pod -l app.kubernetes.io/component=api -o name | head -1)
kubectl -n $NS get secret llmsafespaces-credentials -o jsonpath='{.data.postgres-password}' | base64 -d | sha256sum
kubectl -n $NS debug "$POD" --image=busybox:1.36 --target=api -q -- \
  sh -c 'sha256sum /proc/1/root/var/run/secrets/llmsafespaces/db/postgres-password'
```

A 28P01 burst right after a rotation that stops within a few minutes is
expected: it is the ESO and kubelet lag. If it keeps going after the Secret's
`refreshTime` plus about 2 minutes, the Secret itself is wrong (the role and
the Secret disagree). Fix the source of truth in Secrets Manager, or
`ALTER ROLE` to match it.

## Manual fallback

If the API is still not ready after the Secret is current:

```sh
kubectl -n llmsafespaces rollout restart deploy/llmsafespaces-api
kubectl -n llmsafespaces rollout status  deploy/llmsafespaces-api --timeout=5m
```

This is what fixed the 2027-01-02 outage. It re-reads both the env and the
file, so it also covers the case where the volume mount itself is stale.

## Cluster-side changes (applied outside this repo)

These are the exact diffs for the cluster side. They have not been applied
by this repo. **Never `cdk deploy` from an agent**; the owner runs
`cdk diff` and then `cdk deploy`.

### lenaxia/llmsafespaces-ops-prod

Turn on the heartbeat, and shorten the ESO refresh so the Secret (and so the
mounted file) follows a rotation within minutes instead of up to an hour.

```diff
diff --git a/kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml b/kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml
index f4e53c2..f4da8d2 100644
--- a/kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml
+++ b/kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml
@@ -103,6 +103,19 @@ spec:
         # API is reached via the frontend ingress at /api; no separate
         # API ingress needed.
         enabled: false
+      # INCIDENT 2027-01-02 (API down 07:41-08:53 PT after the RDS master
+      # secret rotated; nothing alerted for 72 min): the readiness
+      # heartbeat. Each replica publishes LLMSafeSpaces/API ApiReady +
+      # DbAuthFailures (Cluster=${CLUSTER_NAME}) every 60s; the
+      # llmsafespaces-aws-cdk MonitoringStack alarm treats MISSING data as
+      # breaching and pages the owner via the GuardDuty alerts topic.
+      # IAM: cloudwatch:PutMetricData on the api IRSA role
+      # (IMAGE_FACTORY_API_ROLE_ARN, aws-cdk ImageFactoryStack). Runbook:
+      # LLMSafeSpaces docs/runbooks/db-credential-rotation.md.
+      readinessHeartbeat:
+        enabled: true
+        region: ${AWS_REGION}
+        cluster: ${CLUSTER_NAME}
 
     controller:
       replicaCount: 1
diff --git a/kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml b/kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml
index e9c9be9..fdf5d4c 100644
--- a/kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml
+++ b/kubernetes/apps/llmsafespaces/llmsafespaces/externalsecret/externalsecret.yaml
@@ -18,7 +18,10 @@ metadata:
   name: llmsafespaces-credentials
   namespace: llmsafespaces
 spec:
-  refreshInterval: 1h
+  # INCIDENT 2027-01-02: 1h let a rotated RDS password reach the pod up
+  # to an hour late. The API re-reads the mounted file per new
+  # connection, so the Secret's freshness IS the outage window: 5m.
+  refreshInterval: 5m
   secretStoreRef:
     kind: ClusterSecretStore
     name: aws-sm
```

### lenaxia/llmsafespaces-aws-cdk

The dead-man's-switch alarms (MonitoringStack) and `cloudwatch:PutMetricData`,
limited to the `LLMSafeSpaces/API` namespace, on the api's IRSA role
(ImageFactoryStack). `npx jest` passed (144 tests; the two synth snapshots
were regenerated with `-u`, and the only change is these resources). Deploy
order: ImageFactoryStack (IAM) and the ops-prod change first, then
MonitoringStack. Otherwise the alarm fires on missing data until the
heartbeat starts, which is a loud first test of the page path.

```diff
diff --git a/lib/image-factory-stack.ts b/lib/image-factory-stack.ts
index 240b729..ebffddb 100644
--- a/lib/image-factory-stack.ts
+++ b/lib/image-factory-stack.ts
@@ -511,6 +511,16 @@ export class ImageFactoryStack extends cdk.Stack {
       actions: ['ecr:DescribeImages', 'ecr:BatchGetImage'],
       resources: [this.repository.repositoryArn],
     }));
+    // The API's readiness heartbeat (chart api.readinessHeartbeat; the
+    // 2027-01-02 outage that paged nobody). This is the API pod's IRSA
+    // role; PutMetricData takes no resource ARN, so the namespace
+    // condition confines it to the heartbeat's namespace.
+    this.apiRole.addToPolicy(new iam.PolicyStatement({
+      sid: 'PublishReadinessHeartbeat',
+      actions: ['cloudwatch:PutMetricData'],
+      resources: ['*'],
+      conditions: { StringEquals: { 'cloudwatch:namespace': 'LLMSafeSpaces/API' } },
+    }));
     this.apiRole.addToPolicy(new iam.PolicyStatement({
       sid: 'ReadFailureLogs',
       actions: ['logs:GetLogEvents'],
diff --git a/lib/monitoring-stack.ts b/lib/monitoring-stack.ts
index 1713c4e..cf67c05 100644
--- a/lib/monitoring-stack.ts
+++ b/lib/monitoring-stack.ts
@@ -66,6 +66,7 @@ export class MonitoringStack extends cdk.Stack {
     this.buildValkeyAlarms(props.valkey);
     this.buildBudgetAlarm(props.monthlyBudgetUsd, props.budgetEmail);
     this.buildEksAlarms(props.clusterName);
+    this.buildApiReadinessAlarms(props.clusterName);
   }
 
   private buildAlertsTopic(email: string): sns.Topic {
@@ -407,4 +408,67 @@ def handler(event, context):
       alarmName: 'llmsafespaces-eks-control-plane-errors',
     }).addAlarmAction(alarmAction);
   }
+  /**
+   * API readiness dead-man's switch (2027-01-02 incident: the API was not
+   * ready for 72 minutes after an RDS master-secret rotation and nothing
+   * alerted).
+   *
+   * Every API replica publishes `LLMSafeSpaces/API ApiReady` (1 when its
+   * own /readyz answers 200, else 0) and `DbAuthFailures` (SQLSTATE 28P01
+   * connection failures) each minute, dimension `Cluster=<clusterName>`
+   * (chart `api.readinessHeartbeat`, LLMSafeSpaces
+   * docs/runbooks/db-credential-rotation.md). MISSING data is breaching:
+   * no replica alive to publish -- crashloop, node or whole cluster down,
+   * IRSA broken -- pages exactly like "no replica ready".
+   *
+   * Owner reach: the alarms publish to the GuardDuty alerts topic (the
+   * owner-confirmed email path, llmsafespaces-aws-cdk #44; a separate CDK
+   * app, referenced by its fixed name) AND this stack's alertsTopic. The
+   * GuardDuty topic is encrypted with a CMK whose key policy admits only
+   * CloudWatch alarms named `llmsafespaces-gd-alerts-*` -- hence the names.
+   *
+   * Latency: 1-minute periods, 2 of 3 breaching -> ALARM ~2-3 min after the
+   * API stops being ready (or stops publishing), plus alarm evaluation and
+   * SNS email delivery: inside the 5-minute budget.
+   */
+  private buildApiReadinessAlarms(clusterName: string): void {
+    const ownerTopic = sns.Topic.fromTopicArn(this, 'OwnerAlertsTopic',
+      `arn:${this.partition}:sns:${this.region}:${this.account}:llmsafespaces-guardduty-alerts`);
+    const actions = [new cwActions.SnsAction(ownerTopic), new cwActions.SnsAction(this.alertsTopic)];
+    const metric = (metricName: string, statistic: string) => new cw.Metric({
+      namespace: 'LLMSafeSpaces/API',
+      metricName,
+      dimensionsMap: { Cluster: clusterName },
+      statistic,
+      period: cdk.Duration.minutes(1),
+    });
+
+    const notReady = new cw.Alarm(this, 'ApiNotReady', {
+      alarmName: 'llmsafespaces-gd-alerts-api-not-ready',
+      alarmDescription: 'LLMSafeSpaces API not ready: no replica answered /readyz 200 (or none is publishing) '
+        + 'for 2 of the last 3 minutes. Runbook: LLMSafeSpaces docs/runbooks/db-credential-rotation.md',
+      metric: metric('ApiReady', 'Maximum'),
+      threshold: 1,
+      comparisonOperator: cw.ComparisonOperator.LESS_THAN_THRESHOLD,
+      evaluationPeriods: 3,
+      datapointsToAlarm: 2,
+      treatMissingData: cw.TreatMissingData.BREACHING,
+    });
+    const authFailing = new cw.Alarm(this, 'ApiDbAuthFailures', {
+      alarmName: 'llmsafespaces-gd-alerts-api-db-auth-failures',
+      alarmDescription: 'LLMSafeSpaces API database connections refused with SQLSTATE 28P01 (wrong password: '
+        + 'a credential rotation not yet picked up). Runbook: LLMSafeSpaces docs/runbooks/db-credential-rotation.md',
+      metric: metric('DbAuthFailures', 'Sum'),
+      threshold: 1,
+      comparisonOperator: cw.ComparisonOperator.GREATER_THAN_OR_EQUAL_TO_THRESHOLD,
+      evaluationPeriods: 1,
+      treatMissingData: cw.TreatMissingData.NOT_BREACHING,
+    });
+    for (const a of [notReady, authFailing]) {
+      for (const action of actions) {
+        a.addAlarmAction(action);
+        a.addOkAction(action);
+      }
+    }
+  }
 }
diff --git a/test/image-factory.test.ts b/test/image-factory.test.ts
index a1b7b1c..b03361a 100644
--- a/test/image-factory.test.ts
+++ b/test/image-factory.test.ts
@@ -327,6 +327,7 @@ describe('ImageFactoryStack (imageFactoryEnabled=true)', () => {
 
     const allows = st.filter((s) => s.Effect === 'Allow').flatMap(actionsOf).sort();
     expect(allows).toEqual([
+      'cloudwatch:PutMetricData',
       'codebuild:BatchGetBuildBatches', 'codebuild:BatchGetBuilds', 'codebuild:BatchGetProjects',
       'codebuild:StartBuildBatch', 'codebuild:StopBuildBatch',
       'ecr:BatchGetImage', 'ecr:DescribeImages',
@@ -334,8 +335,12 @@ describe('ImageFactoryStack (imageFactoryEnabled=true)', () => {
       's3:PutObject',
       'sts:GetCallerIdentity',
     ]);
-    // Only the harmless identity probe is an Allow on '*'.
-    expect(st.filter((s) => s.Effect === 'Allow' && s.Resource === '*').map((s) => s.Sid)).toEqual(['ProbeIdentity']);
+    // Only the harmless identity probe and the namespace-conditioned
+    // readiness heartbeat (PutMetricData takes no resource ARN) are Allows
+    // on '*'.
+    expect(st.filter((s) => s.Effect === 'Allow' && s.Resource === '*').map((s) => s.Sid).sort())
+      .toEqual(['ProbeIdentity', 'PublishReadinessHeartbeat']);
+    expect(bySid.PublishReadinessHeartbeat.Condition).toEqual({ StringEquals: { 'cloudwatch:namespace': 'LLMSafeSpaces/API' } });
     // No push, no repo creation, no PassRole, no plain StartBuild allow.
     for (const forbidden of ['ecr:PutImage', 'ecr:CreateRepository', 'ecr:InitiateLayerUpload', 'iam:PassRole', 'codebuild:StartBuild']) {
       expect(allows).not.toContain(forbidden);
diff --git a/test/stacks.test.ts b/test/stacks.test.ts
index 3ec5fcd..08d7a48 100644
--- a/test/stacks.test.ts
+++ b/test/stacks.test.ts
@@ -606,8 +606,40 @@ describe('MonitoringStack', () => {
   test('Emits RDS + Valkey alarms', () => {
     const { monitoring } = makeApp('mvp');
     const t = Template.fromStack(monitoring);
-    // 4 RDS alarms + 3 Valkey alarms + 1 EKS alarm = 8
-    t.resourceCountIs('AWS::CloudWatch::Alarm', 8);
+    // 4 RDS alarms + 3 Valkey alarms + 1 EKS alarm + 2 API readiness = 10
+    t.resourceCountIs('AWS::CloudWatch::Alarm', 10);
+  });
+
+  // 2027-01-02 incident: the API was not ready for 72 minutes and nothing
+  // alerted. The heartbeat alarm must page when the metric goes MISSING
+  // (cluster down) as well as when it reads 0, and must reach the owner
+  // via the GuardDuty topic (the CMK admits only llmsafespaces-gd-alerts-*).
+  test('API readiness dead-man alarm pages the owner topic on missing data', () => {
+    const { monitoring } = makeApp('mvp');
+    const t = Template.fromStack(monitoring);
+    const alarms = t.findResources('AWS::CloudWatch::Alarm', {
+      Properties: { AlarmName: 'llmsafespaces-gd-alerts-api-not-ready' },
+    });
+    const [props] = Object.values(alarms).map((r) => (r as { Properties: Record<string, unknown> }).Properties);
+    expect(props).toMatchObject({
+      Namespace: 'LLMSafeSpaces/API',
+      MetricName: 'ApiReady',
+      Dimensions: [{ Name: 'Cluster', Value: 'test' }],
+      Statistic: 'Maximum',
+      Period: 60,
+      Threshold: 1,
+      ComparisonOperator: 'LessThanThreshold',
+      EvaluationPeriods: 3,
+      DatapointsToAlarm: 2,
+      TreatMissingData: 'breaching',
+    });
+    expect(JSON.stringify(props.AlarmActions)).toContain(':llmsafespaces-guardduty-alerts');
+    t.hasResourceProperties('AWS::CloudWatch::Alarm', {
+      AlarmName: 'llmsafespaces-gd-alerts-api-db-auth-failures',
+      MetricName: 'DbAuthFailures',
+      Statistic: 'Sum',
+      TreatMissingData: 'notBreaching',
+    } as object);
   });
 
   test('Creates a monthly budget', () => {
```
