# Activation ask — the re-soak's forceRoll gate (the owner's hands)

State at the ask (2026-12-07T03:43Z):

- **The fix is DEPLOYED**: v0.44.28 (tag 8c1e5e6efd, release run 47725218766),
  ops PR #2951 merged, Flux HelmRelease **v688** UpgradeSucceeded 2026-12-07T01:40:43Z
  (Ready 01:41:29Z). The api pods run 0.44.28 with the #2203 wait-freeze guards live.
- **The drift is armed fleet-wide**: every workspace's status shows
  `Agentd Pending Digest: sha256:6bce0bde…` (the .28 agentd) against an older
  effective digest — the OnRefresh policy holds the pods back (the 2026-10-19
  owner ruling: the user owns when their sessions are interrupted). The first
  soak's M1/M3 were vacuous for exactly this reason (zero activation).
- **The pre-activation baseline is recorded**
  (`snapshots/pre-activation-baseline.txt` — both fresh .28 api pods, all-zero
  counters, 01:42:23Z) and the pod IPs pinned (`snapshots/pod-ips.txt`).
- **The review instrument is ready**: PR #2207 (SOAK_EVID_DIR) re-reviewed
  APPROVED with the pin leg; PR #2207 merged at 03:43:39Z (timeline row 17).

## The gate

The re-soak window cannot open without **actual workspace activation** — the
workspaces rolling onto the .28 agentd so the presence publishers start and the
v3 consult engages under the F8 coverage gate. The activation method is the
owner's call, recorded at the lane-4 handoff: **forceRoll — ONCE, this fleet,
only after the fix deploys** (the consent to cut in-flight turns is declared by
the setting itself).

The blocker: **forceRoll is a per-workspace CRD field with no API surface** —
workspace pods are RBAC-scoped with no CR-write path, and the in-pod cluster
access is read-only. The patch needs a cluster-side kubectl actor.

## Option (a) — the recorded directive: forceRoll (the owner's hands)

From any kubeconfig with workspace patch rights:

```sh
# THE ROLL (level-triggered on the armed drift; in-flight turns are cut —
# the consent the recorded directive declares):
for w in $(kubectl get workspaces -n llmsafespaces -o name); do
  kubectl patch -n llmsafespaces "$w" --type merge \
    -p '{"spec":{"agentdDelivery":{"forceRoll":true}}}'
done

# AFTER the rolls complete (minutes) — clear it back (a stale true would
# also cut sessions on the NEXT digest bump; level-triggered, once-only):
for w in $(kubectl get workspaces -n llmsafespaces -o name); do
  kubectl patch -n llmsafespaces "$w" --type merge \
    -p '{"spec":{"agentdDelivery":{"forceRoll":null}}}'
done
```

Suspended workspaces have no pods — the patch is a no-op for them and the
clear pass covers everything uniformly. Active fleet at the ask: 4 workspaces
(`08d4585f…`, `3f9f54e2…`, `60cd2e11…`, `7eaa3f1b…` — the last is this story's
own tooling workspace; its roll cuts this session's turn, so it rolls LAST or
between turns by design — the timeline records it either way).

## Option (a′) — strictly safer, GitOps-executable without hands: Rolling

`controller.agentdDelivery.updatePolicy: Rolling` is a chart value (the
controller's `--agentd-update-policy`): roll on drift **drain-aware (#761)** —
busy sessions defer (no in-flight cuts at all), idle workspaces roll in
minutes; this worker can land it entirely through the ops repo (PR + Flux) and
revert it to `OnRefresh` after the roll. NOT the recorded method — an owner
blessing is required to substitute it.

## Option (b) — the design's fallback: the natural cadence

No roll: the window waits days for natural pod recreations (compute refresh,
suspend/resume). The re-soak defers; M1/M3 stay dark until then.

## What happens on the answer

The window opens on the activated fleet: the activation timeline is recorded
beside the counters (patch time, per-workspace roll completion, channel-fresh
counts from `board_health.presence_channel`), the window-start snapshot is
taken AFTER activation, and the three metrics run non-vacuous — M2 (zero
false-wedge escalations, the hard gate) is the fix's production verification,
ending in the v1 retirement re-decision.
