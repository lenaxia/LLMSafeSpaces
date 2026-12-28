# Worklog: Go build cache moves from memory-charged tmpfs to the workspace PVC

**Date:** 2026-12-27
**Session:** tsk-tonal-inn-refrains: move GOCACHE/GOTMPDIR off the `Medium: Memory` `/sandbox-cache` emptyDir onto the workspace PVC, with an in-pod size bound
**Status:** Complete (PR open, awaiting automated review; the orchestrator merges)

---

## Objective

Since #2420 the Go build cache (`/sandbox-cache/{go-build,gotmp}`) has been an `emptyDir{medium: Memory}` sized `min(memoryLimit/4, 8Gi)`. The settings audit (`01-resources.md` §2.1) measured 855 MB of live shmem. Those pages are charged to the pod's memory cgroup and are never reclaimed while the files exist. A warm cache therefore holds the pod above its memory request, which makes it a preferred node-pressure eviction victim, and builds fail with ENOSPC at limit/4. This lane was observed live: this workspace's own `/sandbox-cache` tmpfs was at 4.0G/4.0G (100%) during the session, and `go vet` failed with `no space left on device`. Goal: put GOCACHE and the build temp dir on a PVC-backed path, delete the memory-backed volume and its dead config, keep the env contract, and cover the cache in the disk-pressure guidance.

---

## Work Completed

### Reading #2420 / #1758 first (design 0080 §1.1, worklogs 1144 and 1451)

The #2420 lane raised two concerns, and #1758 behind it raised a third:

1. **Eviction from ephemeral-storage growth** (#2420 kill path 1). A disk-backed emptyDir whose `SizeLimit` is crossed gets the pod evicted by kubelet mid-turn. **On the PVC:** a PVC is not ephemeral storage. It has no kubelet per-volume `SizeLimit` accounting and no ephemeral-storage eviction. A full PVC fails writes with ENOSPC and the pod stays alive.
2. **Node-disk pressure** (#2420 kill path 2). An emptyDir uses node disk, which feeds node-pressure eviction (neighbors die too). **On the PVC:** the PVC is a separate volume, so nothing is written to node disk.
3. **Cache size bounding** (#1758: 55%→93% PVC fill in minutes, about 5G/hour regrowth, PVC never resized; worklog 1451 states that a PVC-backed cache "would reintroduce the PVC fill #1758 stopped"). This is the one concern the PVC does NOT solve by itself. Go's own trim is age-only (5 days). **Answer:** a new in-pod size bound. `pkg/gocachetrim` plus the agentd loop `cmd/workspace-agentd/gocache_trim.go` trim the least recently used entries above `min(PVC/5, 8Gi)` down to 3/4 of that cap, every 10 minutes. The disk-pressure notice and the existing `go-build-cache` disk-recovery class cover the window where the whole cache is hot.

### Controller

- `pod_builder.go`: removed the `build-cache` volume, its two mounts on the main container and the workspace-setup init, the `buildCacheSizeLimitFor` derivation, and its call. The workspace-setup init now mounts the PVC `home` subPath at `/home/sandbox`. Its root filesystem is read-only, so `go install` needs a writable `GOCACHE`.
- `platform_env.go`: `GOCACHE=/home/sandbox/.cache/go-build`, `GOTMPDIR=/tmp` (constants `goBuildCachePath`/`goBuildTmpDir`). Both stay explicitly SET (the env contract). `/tmp` was chosen because Go MkdirTemps inside GOTMPDIR and never creates it, and `/tmp` always exists. A `~/.cache/gotmp` dir would also collide with the disk-recovery `gotmp-residue` prefix class.
- Dead config removed: `WorkspaceReconciler.BuildCacheSizeLimit`, the `SetupControllers` parameter, the `--workspace-build-cache-size-limit` flag, its usage text and validator (plus `controller/main_buildcache_test.go`), the Helm `controller.workspaceBuildCacheSizeLimit` value and its template arg, and `helm/build_cache_chart_test.go`.

### agentd: the size bound

- `pkg/gocachetrim` (new): `Trim` deletes oldest-mtime entry files until the cache is at or below `TargetBytes` once it exceeds `MaxBytes`. `CapFor(fsTotal)` = `min(fs/5, 8Gi)`, with a 3/4 target. Safety rules:
  - It refuses any dir without Go's cache README (`ErrNotGoCache`).
  - It only touches regular files named `<64hex>-{a,d}` inside the matching 2-hex shard. README, trim.txt, fuzz, foreign files and symlinks are never touched.
  - It never deletes an entry newer than `MinAge` = 2h. Go refreshes mtime on use only when it is more than 1h stale, so a live build of under 1h never loses a file it already resolved.
- `gocache_trim.go`: `runGoCacheTrimmer` reads `GOCACHE` from the env and does nothing when it is unset. That makes it a no-op in the agentd sidecar, whose env carries no GOCACHE and which does not mount /home. It is started from `main.go` (single-container), `supervise_opencode.go` and `pi_supervisor.go` (the sidecar-mode supervisors).

### Disk-pressure guidance

`systemnotices.Notice`: the critical tier says the Go build cache is always safe to clear and that `go clean -cache` is the best first step. The warning tier names it as a safe option and keeps its "Do not delete anything yourself" rule. The disk ratio is statfs of `/workspace`, the same PVC filesystem as the `home` subPath, so the cache counts toward it. The `diskrecovery` manifest comment was updated: `go-build-cache` is now the live cache class, not legacy debris.

### Mixed arch

GOOS/GOARCH and the toolchain ID are inputs to every Go action ID, so an amd64 → arm64 PVC reattach shares no cache entries. The stale arch's entries are never used again, so the LRU size bound removes them first. This is documented in the package doc, in `docs/operator/storage.md` and in README-LLM.

### Docs

README-LLM.md: the build-cache coupling bullet was rewritten, the `/sandbox-cache` row was removed from the ephemeral table, a new "Go build cache on the PVC" subsection was added, and the disk-pressure contract bullets were updated. `docs/operator/storage.md`: the section was rewritten as "The build cache: on the workspace PVC" (history note, size bound, mixed arch), the layout table and mermaid diagram were updated, and the ephemeral-storage amendments were marked superseded. `docs/operator/workspace-sizing.md`: the tmpfs-as-memory paragraph was replaced. CHANGELOG [Unreleased] Changed/Removed. The agent system prompt (`pkg/types/agent_prompt.go`) never referenced `/sandbox-cache`, so no change was needed there. `git grep sandbox-cache` now only hits history (worklogs, design 0080, CHANGELOG history, COORDINATE.md) and one recorded-trace literal in `pkg/agent/opencode/translate_text_stream_2469_test.go`, which is captured fixture data and not agent-facing.

---

## Key Decisions

- **An in-pod LRU trimmer rather than a volume bound.** A PVC subPath cannot carry a size limit. Without a bound, #1758's PVC-fill concern comes back. The trimmer runs the same operation Go's own trim runs concurrently with other go commands (deleting unused entries; a missing entry is a cache miss). Only the policy differs: size instead of 5-day age.
- **Cap `min(PVC/5, 8Gi)` with no knob.** It is 3Gi on the default 15Gi PVC, so the cache alone never pushes a workspace toward the 90% warning tier. 8Gi is the #1758 per-pod ceiling. No operator knob was added, in line with the "no dead config" rule and the fact that nobody has asked for one. Easy to add later if needed.
- **MinAge 2h.** This is the safety floor against deleting files a running build has resolved. Trade-off: if more than the cap is written within 2h, the cache stays over the cap until the entries age. That window is covered by the disk-pressure notice and by disk-recover.

---

## Blockers

None.

---

## Tests Run

Go 1.26.12 linux/arm64 (mise). GOCACHE/GOTMPDIR were redirected to `/tmp/opencode/*` because this pod's `/sandbox-cache` tmpfs was 100% full. Memory was checked before each run. Targeted packages only.

- Born red. The new controller pins fail on the pre-change tree (`build-cache` volume present, `/sandbox-cache` env/mounts, GOCACHE resolving to the memory emptyDir, an 8Gi memory emptyDir). The envtest pin fails with the pre-change `pod_builder.go`/`platform_env.go`/`reconciler.go` stashed. The `pkg/gocachetrim` tests fail against a stub (6 of 7 FAIL). `TestNotice_CoversTheGoBuildCache` fails against the old wording.
- Green:
  - `go test ./controller/internal/workspace/ ./controller/ ./controller/internal/controller/ ./pkg/gocachetrim/ ./pkg/agent/systemnotices/ ./pkg/diskrecovery/ -count=1`
  - `KUBEBUILDER_ASSETS=… go test -tags envtest ./controller/internal/workspace/ -run 'TestEnvtestBuildCache|TestEnvtestPlatformInit_SpecAdmitted'`
  - `go test ./cmd/workspace-agentd/ -run 'TestGoCacheTrimPass|TestRunGoCacheTrimmer|DiskNotice|DiskPressure'`
  - `go test ./api/internal/handlers/ -run DiskPressure`
- `golangci-lint run` on the touched packages, including `--build-tags envtest`: no new issues. The one reported issue, `upload_staging.go:272` G703, was already present on main.
- Helm chart tests not run locally (no helm binary in this pod). The deleted chart pin was the only test of the removed value. CI's `make helm-chart-test` covers the rendered chart.

---

## Next Steps

- After merge and deploy: confirm a workspace pod has no `/sandbox-cache` mount, that `go env GOCACHE` is `/home/sandbox/.cache/go-build`, and that memory `shmem` drops to the credential tmpfs only. Watch agentd logs for `gocache trim: bounded the Go build cache`.
- Existing workspaces keep their old tmpfs until the pod is rebuilt (the next restart/resume). Nothing to migrate: the tmpfs cache dies with the pod.

---

## Files Modified

- `controller/internal/workspace/pod_builder.go`, `platform_env.go`, `reconciler.go`, `build_cache_test.go` (rewritten), `build_cache_envtest_test.go` (new), `security_test.go`
- `controller/internal/controller/controller.go`, `controller/main.go`, `controller/main_buildcache_test.go` (deleted)
- `helm/values.yaml`, `helm/templates/controller-deployment.yaml`, `helm/build_cache_chart_test.go` (deleted)
- `pkg/gocachetrim/gocachetrim.go`, `gocachetrim_test.go` (new)
- `cmd/workspace-agentd/gocache_trim.go`, `gocache_trim_test.go` (new), `main.go`, `supervise_opencode.go`, `pi_supervisor.go`
- `pkg/agent/systemnotices/systemnotices.go`, `systemnotices_test.go`
- `pkg/diskrecovery/manifest.go`
- `README-LLM.md`, `docs/operator/storage.md`, `docs/operator/workspace-sizing.md`, `CHANGELOG.md`
