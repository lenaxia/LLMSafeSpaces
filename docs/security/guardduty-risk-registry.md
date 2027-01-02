# GuardDuty-risk registry

This registry lists every CI or workload behavior that makes Amazon GuardDuty raise findings on our EKS nodes. For each one it gives the finding types, the mitigation and the owner. The aim is that we review a new risk before it lands, instead of hearing about it from AWS Security.

## Why this exists

GuardDuty Malware Protection scanned a CI node and flagged `pi-1.10.0/apps/p4-windows/tools/ui-test.ps1` (Bitdefender `Generic.PWSH.Downloader`):

- The file is unmodified upstream content from the pi release source archive.
- `runtimes/pi/Dockerfile`'s build stage had extracted the whole archive to `/src`, including the Windows desktop app that no Linux build needs.
- It became a SOC Sev-2 ticket and a critical `AttackSequence:EKS/CompromisedCluster` finding, because GuardDuty correlated the "malicious" file with the other signals our CI nodes emit (privileged DinD, new binaries, nested containers).
- The archive came in through the automated pi 1.8.0 → 1.10.0 bump (#2351), which merged with no CI run.

The repo-side audit that followed:

- **Minimal extraction.** Each Dockerfile extracts only what the build needs. `local/dockerfile_archive_extraction_test.go` enforces it.
- **Scanning.** A ClamAV scan covers every downloaded build input and every runtime image ([Malware scan of build inputs](malware-scan.md)).
- **This registry,** with a pin on the workflows.
- **Scanned bumps.** The automated version bumps cannot go green without the scan.

## How the pin works

`tests/ghaworkflows/guardduty_registry_test.go` scans every workflow in `.github/workflows/` (comments stripped) with one detector per behavior below. It fails when:

- a workflow shows a behavior without a row in [`guardduty-risk-registry.tsv`](guardduty-risk-registry.tsv) (behavior, workflow, reason);
- a row no longer matches its workflow, because stale allowances are removed, not kept;
- a detected behavior has no row in the table below, or a row lacks finding types, a mitigation or an owner.

To add a behavior to a workflow:

1. Add the tsv row with the reason.
2. If the behavior is new, add it to the table: the finding types, the mitigation, the owner.
3. Tell the SOC if it will show up on the EKS CI nodes.

There is no other bypass or allowlist. The malware scan has none; the same rule applies there (see [Responding to a detection](malware-scan.md#responding-to-a-detection)).

## Behaviors

The first five have workflow detectors. The last two are covered by the extraction pin and the malware scan, not by workflow text.

<!-- guardduty-behaviors:begin -->
| Behavior | What | Finding types | Mitigation | Owner |
|---|---|---|---|---|
| `privileged-container` | A privileged container: `docker run --privileged`, or `privileged: true` in a pod or compose spec. | PrivilegeEscalation:Kubernetes/PrivilegedContainer, PrivilegeEscalation:Kubernetes/AnomalousBehavior.WorkloadDeployed!PrivilegedContainer, PrivilegeEscalation:Runtime/ContainerMountsHostDirectory, PrivilegeEscalation:Runtime/RuncContainerEscape, PrivilegeEscalation:Runtime/CGroupsReleaseAgentModified | No workflow starts one directly today. Privilege comes only from the DinD runner sets (`dind`). A new one needs a registry row and the SOC told first. | @lenaxia (CI) |
| `dind` | Docker-in-Docker: a `docker:*-dind` image, or a job on a runner with a privileged DinD daemon (`lenaxia-dind-runner`, or the `llmsafespaces-ci` ARC set that `vars.CI_RUNNER` selects). | PrivilegeEscalation:Kubernetes/PrivilegedContainer (the DinD sidecar), PrivilegeEscalation:Runtime/DockerSocketAccessed, Execution:Runtime/NewBinaryExecuted, Execution:Runtime/NewLibraryLoaded, AttackSequence:EKS/CompromisedCluster (as a correlated signal) | Trusted actors only (`hack/ci-trusted-actor.sh`); publishing stays GitHub-hosted; read-only token; no IMDS, Pod Identity, service-account token or Kube API reach, proved by `ci-runner-canary.yml` ([Self-hosted CI runners](../ci/self-hosted-runners.md)). Third-party inputs are scanned on GitHub-hosted runners first ([Malware scan](malware-scan.md)). | @lenaxia (CI) |
| `kind` | A kind cluster: privileged node containers with kind's own host mounts (`/lib/modules`, container state volumes) running kubelet, containerd and runc. | PrivilegeEscalation:Runtime/ContainerMountsHostDirectory, PrivilegeEscalation:Runtime/RuncContainerEscape, Execution:Runtime/NewBinaryExecuted, Execution:Runtime/NewLibraryLoaded | Throwaway cluster per job, deleted at job end; `local/kind-cluster*.yaml` add no `extraMounts`; nothing in it holds AWS credentials; `kindest/node` images are digest-pinned. | @lenaxia (CI) |
| `docker-socket` | The host Docker socket (`/var/run/docker.sock`) mounted into a container, or addressed directly. | PrivilegeEscalation:Runtime/DockerSocketAccessed, Persistence:Kubernetes/ContainerWithSensitiveMount, PrivilegeEscalation:Kubernetes/AnomalousBehavior.WorkloadDeployed!ContainerWithSensitiveMount | No workflow does this today; the DinD daemons are per-pod. A new one needs a registry row with a reason. | @lenaxia (CI) |
| `kubectl-exec` | `kubectl exec` into a pod. | Execution:Kubernetes/ExecInKubeSystemPod (kube-system), Execution:Kubernetes/AnomalousBehavior.ExecInPod (EKS audit log), Execution:Runtime/NewBinaryExecuted and Execution:Runtime/SuspiciousCommand (the exec'd process on the node) | Only against pods in the job's own kind cluster, never an EKS API (CI holds no EKS credentials); read-only probes (`ls`, `stat`, `test`, `psql` queries, one RPC curl). Operators exec'ing into production pods are outside CI and go through the ops runbooks. | @lenaxia (CI) |
| `new-binaries` | A job or build downloads and runs a binary that is not in the runner image or the base image (for example the kind binary the kind lanes download, or the bun/opencode/pi binaries in the runtime builds). | Execution:Runtime/NewBinaryExecuted, Execution:Runtime/NewLibraryLoaded, Execution:Runtime/ModifiedBinary | Tools come preinstalled with sha256 pins in the runner image (`.github/ci-runner-image/Dockerfile`); runtime-image downloads are pinned and listed in `hack/malware-scan/downloads.tsv` (`local/malware_scan_manifest_test.go`) and ClamAV-scanned. The two canary kind downloads (`ci.yml` sdk-canary, `ci-runner-canary.yml`) use the runner image's kind pin (`KIND_VERSION`/`KIND_SHA256`) and are sha256-verified before use (#2828, pinned by `tests/ghaworkflows/kind_pin_test.go`). The heavy kind legs' kind downloads are not yet verified; `kind_pin_test.go` lists them in a shrink-only allowlist until they move to the pin. | @lenaxia (CI) |
| `third-party-archive-windows-scripts` | A third-party archive whose contents include Windows scripts or binaries (`.ps1/.bat/.cmd/.exe/.dll/.vbs/.msi`) extracted on a build node or into an image. The 2027-01 incident. | Execution:EC2/MaliciousFile, Execution:Kubernetes/MaliciousFile, Execution:Container/MaliciousFile (GuardDuty Malware Protection), AttackSequence:EKS/CompromisedCluster | Minimal extraction with explicit include/exclude lists; an exclude-only extraction must exclude every Windows extension (`local/dockerfile_archive_extraction_test.go`). The pi build fails if a Windows file survives extraction. The ClamAV scan lists every Windows file in the downloads and images, and fails on any detection ([Malware scan](malware-scan.md)). | @lenaxia (platform security) |
<!-- guardduty-behaviors:end -->

## Known Windows files in build inputs

These are reviewed and none of them is extracted. The malware scan's job summary lists them on every run.

| Archive | Files | Why they stay in the download |
|---|---|---|
| pi release source (`runtimes/pi/Dockerfile`) | 13: `apps/p4-windows/**/*.ps1`, `pi-test.bat`, `pi-test.ps1` | Upstream ships one source archive with a published sha256. The Linux build needs most of it, and the Windows app tree is excluded at extraction. |
| node (`.github/ci-runner-image/Dockerfile`) | 35 corepack/npm `.ps1`/`.cmd` shims | The official Linux tarball includes them. They are excluded at extraction. |

## Reporting to the SOC

For anything in this registry that GuardDuty flags on the CI cluster:

- Point the SOC at the behavior's row: what it is, the mitigation, the owner.
- For a Malware Protection finding, attach the malware scan run for the same inputs.

A finding that matches no row is a real incident until proven otherwise: follow [Responding to a detection](malware-scan.md#responding-to-a-detection).
