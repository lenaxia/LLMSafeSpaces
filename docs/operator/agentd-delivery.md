# Agentd Overlay Delivery (Image Volume)

Operational guide for delivering `workspace-agentd` via a digest-pinned
image volume (#863), instead of the binary baked into `runtimes/base`.

## What it is

When enabled, every workspace pod receives:

- an **image volume** (`/agentd`) whose content is the standalone
  `ghcr.io/lenaxia/llmsafespaces/agentd` image — a `FROM scratch`
  artifact containing the `workspace-agentd` binary and (since #1416)
  the public CA bundle at `/etc/ssl/certs/ca-certificates.crt` — Go's
  default system-roots path — so the agentd sidecar's TLS egress
  (workflow `http` nodes) verifies against real roots,
- mounted **read-only** on the workspace container (the CA bundle file
  rides along; the kubelet image volume serves the whole image),
- with the binary's **per-arch sha256** pinned in the pod spec env,
- verified by the supervisor itself before any work (`runSupervisorSelfVerify`, `sha256sum` vs pin — design 0053 S3 moved the deleted entrypoint's bash verify into the binary; exit 81/82 unchanged).

The workspace image still owns everything user-facing (distro, packages,
opencode). Only the platform supervisor binary moves to platform cadence:
any pod (re)creation — launch, resume-from-suspend, controller-initiated
restart — pulls the **currently pinned** agentd. "The image is the
workspace" is preserved.

## Enabling

Set ONE value — the image, in the canonical tag+digest form every
digest-aware dependency bot manages:

```yaml
controller:
  agentdDelivery:
    image: ghcr.io/lenaxia/llmsafespaces/agentd:dev@sha256:<manifest-digest>
```

That single coordinate carries the whole verify contract: CI stamps the
per-arch binary sha256s onto the image index as OCI annotations (covered
by the digest — they cannot desync), and the controller resolves them at
startup, caching the result in the `llmsafespaces-agentd-pins`
ConfigMap so a registry outage at controller boot does not brick
startup. The supervisor sha256 self-verify, exit codes, conditions, and
alerts are unchanged from the original design.

Requirements (enforced at the Helm render and again at controller
startup):

- `image` must carry a **digest** (`repo:tag@sha256:…` — the tag may
  move, the digest must not be dropped): the digest is what the
  supervisor trust chain resolves through,
- `binarySHA256Amd64`/`binarySHA256Arm64` are OPTIONAL per-image
  overrides (break-glass): set BOTH or NEITHER,
- the binary path inside the image is fixed:
  `/usr/local/bin/workspace-agentd`.

Design 0053 §4.5 (S3): there is NO legacy mode — `image` is mandatory
and the Helm render fails when it is empty (the controller refuses to
build pods without the pin; the base image contains no agentd to fall
back to).

**RBAC:** enabling agentdDelivery adds two rules for the outage cache:
`get`/`update` on configmaps scoped by `resourceNames` to the single
`llmsafespaces-agentd-pins` ConfigMap, plus a separate unscoped
`create` rule (Kubernetes cannot resourceNames-scope creation — the
object does not exist yet). It does not depend on any other feature's
permissions.

## Keeping it updated (Renovate / Dependabot)

**Renovate — first-class.** Because the pin is one docker tag+digest
line, Renovate's `helm-values` manager maintains it automatically. In
the repo holding your Helm values:

```json
{
  "extends": ["config:recommended", "docker:pinDigests"],
  "packageRules": [
    {
      "description": "agentdDelivery digest bumps are self-contained",
      "matchManagers": ["helm-values"],
      "matchDepNames": ["ghcr.io/lenaxia/llmsafespaces/agentd"],
      "automerge": true,
      "automergeType": "pr"
    }
  ]
}
```

A digest bump is SAFE BY CONSTRUCTION: the binary hashes are derived
from the new digest's annotations at controller startup, never
independently updated. There is deliberately nothing else for a bot to
touch.

**Dependabot — not applicable.** Dependabot has no manager for Helm
values files or generic image digests. For manual updates, the
`merge-agentd` CI job prints the exact image line for its commit (its
"Print Helm values block" step); copy that single line.

**Break-glass override.** If you must pin hashes explicitly (e.g. an
air-gapped mirror stripping annotations), set both:

```yaml
controller:
  agentdDelivery:
    image: <mirror>/agentd:dev@sha256:<digest>
    binarySHA256Amd64: "<64-hex>"
    binarySHA256Arm64: "<64-hex>"
```

CI's merge job output includes the current binary hashes alongside the
digest. An override pair overrides annotations per-arch; a one-sided
pair fails the Helm render.

## Rollout / rollback

Roll **forward** by updating the image line to a newer digest and
running `helm upgrade`. The controller Deployment restarts; **existing
pods keep their old pin** (pod specs are immutable) and pick up the new
agentd the next time their pod is recreated.

Roll **back** the same way: pin the old digest back. Pods created in the
meantime verify against their own pod-spec pins, so a mixed-version fleet
is safe — each pod's supervisor only ever trusts its own immutable spec.

To force a single workspace onto the new agentd immediately: suspend and
resume it (or bump `spec.restartGeneration`) — or see `forceRoll` below.

## Update policy: `OnRefresh` vs `Rolling` (#1746)

**Ruling (2026-10-19): a platform upgrade must not roll workspace pods.
The user owns when their sessions are interrupted.** Whether a desired
digest change applies to a RUNNING pod is a policy, resolved per
workspace as:

1. `spec.agentdDelivery.updatePolicy` on the Workspace (operator-set via
   kubectl, like `spec.runtimeClass`; the user API does not expose it),
2. else the instance default `controller.agentdDelivery.updatePolicy`
   (Helm) → `--agentd-update-policy`,
3. else **`OnRefresh`** — the product posture.

`updatePolicy` carries NO CRD default on purpose: an `agentdDelivery`
object written WITHOUT it — e.g. the `forceRoll`-only patch below —
keeps inheriting the instance default. A schema default would silently
stamp `OnRefresh` on that partial write and pin the workspace away from
an instance-wide `Rolling` forever (r2 review finding; pinned by
`agentd_delivery_crd_semantics_test.go`).

| Policy | Digest bump on a running pod | Sessions |
|---|---|---|
| `OnRefresh` (default) | **No touch.** Desired digest recorded on status (`agentdPendingDigest`); applies at the next natural pod recreation — compute refresh (`restartGeneration` bump), suspend/resume, or any controller-initiated recreation. | Never interrupted by the platform. |
| `Rolling` | Pod recreated on digest drift, **drain-aware** (#761): deferred behind busy sessions until idle, until no busy session shows activity for `controller.sessionDrainNoProgressWindow` (default 5m; the cut turns are re-driven by the new pod's boot replay), or `controller.sessionDrainMaxWait` (default 60m). | Polite: one workspace at a time, waits for in-flight turns. |
| `agentdDelivery.forceRoll: true` (any policy) | **Immediate** roll on drift; the session drain is BYPASSED — in-flight turns are cut. The security-critical escape hatch (e.g. a compromised agentd binary). Level-triggered: no drift = no-op. **Clear it after use** — a stale `true` also cuts sessions on the NEXT digest bump. | Cut immediately; the operator setting it declares that consent. |

```yaml
# Instance-wide pin (helm values) — only needed to pin Rolling:
controller:
  agentdDelivery:
    updatePolicy: Rolling

# Per-workspace override / escape hatch (kubectl patch):
kubectl patch workspace my-ws --type=merge -p \
  '{"spec":{"agentdDelivery":{"updatePolicy":"Rolling"}}}'
kubectl patch workspace my-ws --type=merge -p \
  '{"spec":{"agentdDelivery":{"forceRoll":true}}}'
```

### Drift visibility

The Workspace status carries two fields (also surfaced by the API's
`GET /workspaces/{id}/status` for the dashboard):

- `status.agentdEffectiveDigest` — the digest (`sha256:…`) the current
  pod was **built with** (empty in legacy baked-in mode),
- `status.agentdPendingDigest` — the **desired** digest while it differs
  from effective and no roll has converged yet: "agentd X pending —
  applies on next refresh". Empty when converged.

Drift compares the **digest portion only** — a repo/tag re-pin of the
same digest is not drift, so Renovate tag bumps never churn the fleet.

### N-1 compatibility

Under `OnRefresh`, a platform upgrade leaves running pods on agentd N-1
against API N until their next recreation (a suspended workspace can lag
indefinitely — it rebuilds with the current digest at resume). The
worker-tool seam (`/internal/v1/automation/board/*`: `board_heartbeat`,
`board_report_throttle`, `board_move_stage`, `board_read`) is therefore
pinned as a **tested skew matrix**, not an assumption: the wire form of
every still-supported agentd release is frozen in
`pkg/board/worker_compat.go`, replayed against the current API
(`api/internal/handlers/board_worker_compat_1746_test.go`) and matched
by the live client (`pkg/agent/opencode/loopback_board_wire_1746_test.go`).
A wire-form change must land as a NEW frozen set (or a `/internal/v2`
route) — never a silent mutation of v1.

## Version visibility & skew detection (RC-A, 2026-10-30)

An N-1 fleet is the **by-design** posture of `OnRefresh` — but an
INVISIBLE one is not. On 2026-10-30 a pod ran agentd v0.44.7
(commit `6ce1859f`, built Oct 29 02:08) for ~15 hours after v0.44.9
shipped a spawn fix; discovering the skew required manually curling the
pod's admin healthz (`localhost:4098/v1/healthz`). The controller's
15s liveness poll of that SAME endpoint now closes the gap:

**Visibility** — every live pod's RUNNING agentd build identity rides
the Workspace status (and the API's `GET /workspaces/{id}/status`):

- `status.agentdVersion` / `status.agentdCommit` /
  `status.agentdBuildTime` — the self-reported `version` /
  `commit_sha` / `build_time` from healthz. Cleared while the pod is
  unreachable; `GET /workspaces/{id}/status` omits them when empty.

**Skew detection** — the reported version is compared against the
fleet release the controller itself was deployed with (the chart
`appVersion`; the release pipeline stamps the controller and every
agentd with the same version). Older ⇒ four automatic flags:

| Surface | Signal |
|---|---|
| Condition | `AgentdVersionStale=True` (`ReasonAgentdVersionStale`) with both versions in the message; `False/AgentdVersionCurrent` when current; `False/AgentdVersionUnknown` when not comparable (an unstamped build on either side — reported honestly, never guessed) |
| Event | `AgentdVersionStale` Warning exactly-once per (agentd, fleet) version pair |
| Metrics | `llmsafespaces_workspace_agentd_version_skew{workspace_id}` = 1 while stale (alert on persistence) and `..._version_skew_detected_total` once per episode |
| Alert | `LLMSafeSpacesAgentdVersionSkew` (warning, `for: 2h`) — N-1 for hours is expected; N-1 for hours AFTER the alert means the runbook below has not been run |

**Gauge lifecycle — the series dies with the pod.** A verdict is a
property of a live pod's running agentd, so the controller deletes the
series on every indefinite no-pod exit: workspace termination (the
runbook's "gauge drops to 0" convergence is always achievable),
suspension (a suspended workspace rebuilds with the CURRENT digest at
resume — converges by construction), the health-restart path, and the
legacy Failed self-heal. A TRANSIENT unreachable scrape deliberately
does not clear it (the last live verdict stays latched; a truly dead
pod reaches the health-failure restart within the 3-failure threshold,
which does clear it) — so the alert can never be held open by a
workspace whose pod no longer exists, and never flaps on blips.

**Comparison semantics**: numeric dot segments compared left-to-right
(`0.44.7 < 0.44.11`), tolerating a `v` prefix, ignoring prerelease and
build-metadata suffixes. An agentd NEWER than the controller (a Renovate
digest bump between releases) reads as current — ahead is not this
failure class. A pre-2026-08-15 agentd (healthz `version` carried
OPENCODE's version; the `commit_sha`/`build_time` identity fields did
not exist) is reported `AgentdVersionUnknown` — its version is never
mirrored or compared. Digest drift (`agentdPendingDigest`, above)
remains the authoritative "your pod was not rebuilt" signal; the
version surfaces make it human-readable and alertable.

### Runbook: refreshing workspace agentds on a fleet release

Detection is automatic (above); the roll is a choice, by policy:

1. **Default (`OnRefresh`)**: do nothing — each workspace picks up the
   new agentd at its next natural pod recreation (compute refresh,
   suspend/resume). The skew alert persists until then; that is the
   posture working as designed.
2. **Polite fleet roll**: set `controller.agentdDelivery.updatePolicy:
   Rolling` (Helm, instance-wide) or patch a single workspace — pods
   recreate on drift through the #761 session drain (deferred behind
   busy sessions).
3. **Immediate (security-critical)**: `kubectl patch workspace <name>
   --type=merge -p '{"spec":{"agentdDelivery":{"forceRoll":true}}}'` —
   roll NOW, drain bypassed; clear the flag after use.

After any roll, confirm convergence: the `AgentdVersionStale` condition
flips to `False/AgentdVersionCurrent`, the per-workspace gauge drops to
0, and `status.agentdVersion` reports the fleet release.

## Behavior on verification failure

| Supervisor self-verify outcome | Exit | What happens |
|---|---|---|
| sha256 matches pin | 0 | exec overlay binary; pod sets `AgentdVerified=True` |
| sha256 mismatch | **81** | refuse to exec — **no fallback**; CrashLoopBackOff |
| pinned binary missing | **82** | refuse to exec; CrashLoopBackOff |
| verify disabled | — | removed with the legacy mode (design 0053 S3); the marker env is always set |

On 81/82 the controller:

- sets the Workspace condition `AgentdVerified=False`
  (`AgentdVerificationFailed` / `AgentdOverlayMissing`),
- emits a Warning event on the Workspace with **expected vs observed
  digest** and the node name,
- increments
  `llmsafespaces_workspace_agentd_verify_failures_total{outcome,node,agentd}`,
- deliberately does **not** enter the crashloop recovery machinery —
  restarting cannot fix a digest mismatch; the workspace stays in its
  current phase (Active or Creating) with the condition set, requeued at
  a slow cadence.

A Prometheus alert (`LLMSafeSpacesAgentdVerificationFailed`, severity
**critical**, fires on any increase) is shipped in the chart.

## Investigating a firing alert

Triage by comparing the observed digest from the event message:

- **Observed == the sha256 of another agentd release you know** →
  rollout drift: the pod spec pin and the registry content disagree
  (usually a bad values update). Fix the pins; recycle the pod.
- **Observed == your pin, but pin != image content** → the values block
  was assembled from mismatched CI runs. Re-copy the block from a single
  `merge-agentd` step output.
- **Unknown digest** → tampering or corruption. Treat as a security
  incident: the workspace refused to run the swapped binary, which is
  the designed outcome. Preserve the pod (`kubectl get pod -o yaml`) and
  the event, then investigate the node.

## gVisor note

Image volumes are served through the runsc gofer as read-only mounts;
first-pod-on-node pull cost applies per digest. The agentd image is
~25 MB per arch plus ~220 KB of CA roots (#1416). If resume latency on gVisor nodes ever breaches budget,
a chart-gated pre-puller DaemonSet is the fallback (deliberately not
built until measured — see #863).
