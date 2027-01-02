# Worklog: Workspace gVisor spike + design

**Date:** 2027-01-01
**Session:** tsk-slick-rosemary-picnics (owner order P0): find out why workspace `runtimeClassName` is empty, run a spike of real workspaces under gVisor, and design the path back.
**Status:** Complete (design + spike; nothing rolled out)

---

## Objective

Explain why workspace pods run without a RuntimeClass. Run real workspace pods under runsc on kind and record what breaks. Write `design/NNNN_2027-01-01_workspace-gvisor.md` covering the node pool, RuntimeClass, controller, migration, gaps, cost and rollback.

## What was done

- History from ops-prod, aws-cdk and this repo:
  - gVisor was on in production from 2026-06-30 (`cb38bb3`) to 2026-12-22. It was flipped three times in 30 minutes that day (`88d5716`, `4df3142`, `7236f75`) and ended off, because the API ClusterIP timed out from gVisor pods and that broke resync-secrets.
  - The chart and controller machinery (Epic 51 S51.1) was never removed, so no code change is needed to make `runtimeClassName` configurable.
- Root-caused the 12-22 failure: Cilium 1.17.6 with `kubeProxyReplacement` and socket-LB active in pod namespaces. The documented fix is `socketLB.hostNamespaceOnly=true`. The spike leg `netpath.sh` checks this.
- Spike kit in `local/gvisor-spike/` and `.github/workflows/workspace-gvisor-spike.yml`, with two legs:
  - Cilium KPR, tested before and after the fix.
  - Chart `gvisor.enabled=true` in the sidecar topology, with real opencode and pi workspaces under runsc compared against an admin-opted-out runc workspace.
- Spike runs 53208418998 and 53212335151 (both green):
  - Network: under Cilium KPR with socket-LB in all namespaces, gVisor pods fail 0/20 on every ClusterIP and DNS lookup. With `hostNamespaceOnly` they pass 20/20.
  - Workspaces: the opencode and pi workspaces booted under gVisor with 0 restarts, and the harnesses served.
  - Costs: compiles +16-34%, fork/exec 2-6×, fsync unchanged. The fixed memory cost is at most about 100 MiB.
  - Gap G1: cgroupfs is absent inside the sandbox, so agentd's memory guards fall back to the node's `/proc/meminfo`.
- Fixed `local/lib/gvisor.sh`: upstream renamed the repo (google/gvisor → gvisor/gvisor), which broke all runsc provisioning in CI.
- Fixed the `probe.py` dispatch bug: round 1 skipped the Python probes.
- Review round: the netpath probe now records a client that never goes Ready and continues, instead of failing the leg. Removed the dead cross-container probes. Added companion pins in `local/gvisor_spike_script_test.go` (syntax, record-and-continue, opt-out manifest, probe dispatch, workflow shape), each mutation-checked.

## Decisions

- Node pool: a dedicated tainted AL2023 group with runsc installed from user data before nodeadm runs. The privileged installer DaemonSet, which is in the GuardDuty finding class, is retired. Bottlerocket and Fargate are rejected.
- The chart becomes the single owner of the RuntimeClass, with optional `overhead` and `scheduling` blocks. That goes in a separate, no-op-by-default PR, not this one.
- gVisor is on by default for new workspaces in the production overlay once the soak passes. The chart default stays off. Opt-out stays admin-only.

## Next steps

- Owner go/no-go on the phase 0 change (Cilium `hostNamespaceOnly`).
- The chart PR for RuntimeClass `overhead`/`scheduling`.
- The CDK `WorkspaceGvisorNodes` group.
