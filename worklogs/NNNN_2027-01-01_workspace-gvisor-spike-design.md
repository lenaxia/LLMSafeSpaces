# Worklog: Workspace gVisor spike + design

**Date:** 2027-01-01
**Session:** tsk-slick-rosemary-picnics (owner order P0): find out why workspace `runtimeClassName` is empty, run a spike of real workspaces under gVisor, and design the path back.
**Status:** Complete (design + spike; nothing rolled out)

---

## Objective

Explain why workspace pods run without a RuntimeClass. Run real workspace pods under runsc on kind and record what breaks. Write `design/NNNN_2027-01-01_workspace-gvisor.md` covering the node pool, RuntimeClass, controller, migration, gaps, cost and rollback.

---

## Work Completed

### History
- ops-prod ran gVisor from 2026-06-30 (`cb38bb3`) to 2026-12-22. That day it was flipped three times in 30 minutes (`88d5716` off, `4df3142` on, `7236f75` off) and ended off, because the API ClusterIP timed out from gVisor pods and that broke resync-secrets.
- The chart and controller machinery (Epic 51 S51.1: `gvisor.enabled`, `--default-runtime-class`, the admin-gated `spec.runtimeClass`) is intact, so `runtimeClassName` is already configurable.

### Spike kit and runs
- The kit is `local/gvisor-spike/` (netpath.sh, workspace.sh, probe.sh, probe.py, kind-cilium.yaml) plus `.github/workflows/workspace-gvisor-spike.yml`. It runs on hosted runners, on PRs that touch those paths or on dispatch.
- Runs 53208418998 and 53212335151 were both green.
- **Network:** under Cilium 1.17.6 with KPR and socket-LB in all namespaces, gVisor pods fail 0/20 on every ClusterIP, kube-dns and the apiserver, while pod IPs pass 20/20. This is production's signature. With `socketLB.hostNamespaceOnly=true` every row passes 20/20.
- **Workspaces:** real controller-built opencode and pi workspaces ran under gVisor with 0 restarts, and the harnesses served (pi: 60 models). Resume takes about 16.5 s.
- **Costs:** compiles +16-34%, fork/exec and metadata 2-6×, fsync unchanged. The fixed memory cost is at most about 100 MiB.
- **Gap G1:** cgroupfs is absent inside the sandbox, so agentd's memory guards fall back to the node's `/proc/meminfo`.

### Fixes found along the way
- `local/lib/gvisor.sh`: upstream renamed the repo (google/gvisor → gvisor/gvisor). The old alias's first redirect is now the rename, not the tag, so every runsc provisioning in CI failed closed. The script now queries the canonical repo.
- `probe.py`: dispatch checked the label instead of the probe name, so round 1 skipped the Python probes.

### Review rounds
- netpath.sh records a client that never goes Ready and continues.
- workspace.sh's `launch_ws` records a refused apply or a failed DB seed per workspace and continues.
- Removed the dead cross-container probes.
- Added companion pins in `local/gvisor_spike_script_test.go`.

### Design
- `design/NNNN_2027-01-01_workspace-gvisor.md`: summary, history, the spike (§3.1 network, §3.2 workspaces), node pool, Cilium, RuntimeClass, controller, migration phases 0-4, gaps G0-G10, rollout gates, rollback and cost.

---

## Key Decisions

- Node pool: a dedicated, tainted AL2023 group with runsc installed from user data before nodeadm runs. This retires the privileged installer DaemonSet, which is in the GuardDuty finding class. Bottlerocket and Fargate are rejected.
- Phase 0 is Cilium `socketLB.hostNamespaceOnly=true`, before any gVisor pod.
- The chart is the single owner of the RuntimeClass, with optional `overhead` (128Mi/50m) and `scheduling` blocks. That goes in a separate, no-op-by-default PR, not this one.
- gVisor is on by default for new workspaces in the production overlay once the soak passes. The chart default stays off. Opt-out stays admin-only.
- G1 (a downward-API limit env for agentd) is a prerequisite for default-on.

---

## Blockers

None for this story. The rollout needs the owner's go (phase 0 and the follow-up PRs).

---

## Tests Run

- `go test ./local/ -run GvisorSpike`: PASS. 7 pins: syntax/parse, netpath record-and-continue, the opt-out manifest, launch_ws record-and-continue (apply denied, seed failed), probe dispatch, battery re-keying, workflow shape.
- Mutation checks, each of which went red with its guard removed: the netpath readiness guard, the launch_ws guard and the probe.py argv fix.
- `go test ./local/ -run Gvisor` (including `TestUS70GvisorCanonicalRepo` and the resolve_tag/verify_bundle pins): PASS.
- `go test ./local/ ./tests/ghaworkflows/ ./pkg/repolint/`: PASS.
- CI spike runs 53208418998 and 53212335151: both jobs green.

---

## Next Steps

- Owner go/no-go on phase 0 (the Cilium value in ops-prod).
- The chart PR for RuntimeClass `overhead`/`scheduling`, with helm unit tests.
- The G1 PR: downward-API limit env, with the agentd fallback denominator.
- CDK `WorkspaceGvisorNodes`, then the phase 1 canary soak against design §7.

---

## Files Modified

- `design/NNNN_2027-01-01_workspace-gvisor.md` (new)
- `worklogs/NNNN_2027-01-01_workspace-gvisor-spike-design.md` (new)
- `.github/workflows/workspace-gvisor-spike.yml` (new)
- `local/gvisor-spike/netpath.sh`, `workspace.sh`, `probe.sh`, `probe.py`, `kind-cilium.yaml` (new)
- `local/gvisor_spike_script_test.go` (new)
- `local/lib/gvisor.sh` (canonical repo)
- `local/us70_harness_script_test.go` (fixture URLs + `TestUS70GvisorCanonicalRepo`)
