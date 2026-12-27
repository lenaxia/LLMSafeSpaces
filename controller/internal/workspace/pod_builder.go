package workspace

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/lenaxia/llmsafespaces/controller/internal/freemodels"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func (r *WorkspaceReconciler) buildPod(ctx context.Context, workspace *v1.Workspace) (*corev1.Pod, error) {
	uid := string(workspace.UID)
	name := podName(workspace.Name, uid)

	runtimeImage, runtimeEnvName, err := resolveRuntimeImage(ctx, r.directReader(), workspace.Spec.Runtime)
	if err != nil {
		return nil, fmt.Errorf("resolving runtime image: %w", err)
	}

	// Design 0053 §4.5: both overlay pins are mandatory — there is no
	// baked-fallback mode. Fail the build loud rather than silently
	// producing a pod that PATH-lookups binaries the base no longer has.
	if err := r.validateOverlayDeliveryPins(); err != nil {
		return nil, err
	}

	// S5 (pi-scoping §6): the workspace's harness selects its overlay,
	// supervisor subcommand, and sidecar env. An unselectable harness
	// (delivery unpinned, or pi without the sidecar topology) fails the
	// build loud — the caller surfaces it as a terminal configuration
	// error, never a crash-looping pod.
	if err := r.validateWorkspaceHarness(workspace); err != nil {
		return nil, err
	}

	// F1.4.2 (Epic 17): Read the per-workspace admin token from the
	// password Secret. Used as the `Authorization: Bearer <token>`
	// header for the readiness probe so kubelet can hit the
	// authenticated /v1/readyz endpoint. ensurePasswordSecret() runs
	// in handlePending before buildPod is reached, so the Secret
	// is guaranteed to exist; if Get fails we fall back to omitting
	// the header (probe will fail closed and the pod won't be ready
	// — observable + safe).
	//
	// #887 D5.1: when the Secret carries the DISTINCT `admin-token`
	// key, delivery switches to file mode — the token is installed at
	// /sandbox-cfg/admin-token (0400, init container) and referenced via
	// AGENTD_ADMIN_TOKEN_FILE. Env delivery (token == password) survives
	// only for legacy Secrets that predate the upsert; it must never be
	// used for newly-built pods because opencode passes its full env to
	// every tool process it spawns.
	adminToken := ""
	adminTokenDistinct := false
	pwSec := &corev1.Secret{}
	if pwErr := r.Get(ctx, types.NamespacedName{Name: passwordSecretName(workspace.Name), Namespace: workspace.Namespace}, pwSec); pwErr == nil {
		if v, ok := pwSec.Data["admin-token"]; ok && len(v) > 0 {
			adminToken = string(v)
			adminTokenDistinct = true
		} else if v, ok := pwSec.Data["password"]; ok {
			adminToken = string(v)
		}
	}

	labels := map[string]string{
		LabelApp:       AppName,
		LabelComponent: ComponentWorkspace,
		LabelWorkspace: workspace.Name,
		LabelRuntime:   sanitizeLabelValue(workspace.Spec.Runtime),
		LabelTenant:    sanitizeLabelValue(tenantID(workspace.Spec.Owner)),
	}
	// The label map is a CLOSED literal: nothing from the Workspace's
	// metadata.labels/annotations (where the API's user-supplied
	// CreateWorkspaceRequest.Labels land) is ever copied onto the pod.
	// LabelOwnerUser is the k8s MCP grant selector — spec.owner only.
	if owner := ownerUserLabelValue(workspace.Spec.Owner); owner != "" {
		labels[LabelOwnerUser] = owner
	}

	annotations := map[string]string{
		"llmsafespaces.dev/created-by": "controller",
	}
	if runtimeEnvName != "" {
		annotations["llmsafespaces.dev/runtime-env"] = runtimeEnvName
	}

	trueVal := true
	falseVal := false

	// Computed before the container literal so both Resources and the
	// tool-parallelism env derive from the same quantities.
	requirements := resourceRequirementsFor(workspace)

	mainContainer := corev1.Container{
		Name:  "workspace",
		Image: runtimeImage,
		// Design 0053 §4.1: entrypoints are deleted; the pod execs the
		// digest-pinned agentd binary directly (the supervisor self-
		// verifies before any work — exit 81/82, same contract the
		// entrypoint's bash enforced). Sidecar mode re-points Args at
		// `supervise-opencode` (agentd_sidecar.go).
		Command: []string{agentdMountPath + agentdBinaryRelPath},
		Args:    []string{"--supervise"},
		Ports: []corev1.ContainerPort{
			{ContainerPort: agentd.AgentPort, Name: "opencode", Protocol: corev1.ProtocolTCP},
			{ContainerPort: agentd.AgentdPort, Name: "agentd", Protocol: corev1.ProtocolTCP},
			{ContainerPort: agentd.AgentdAdminPort, Name: "agentd-admin", Protocol: corev1.ProtocolTCP},
		},
		Env: append([]corev1.EnvVar{
			{Name: "WORKSPACE_ID", Value: workspace.Name},
			{Name: "WORKSPACE_DIR", Value: agentd.WorkspacePath},

			// The C1 hard fleet cap (the 2026-12-18 incident's missing
			// bound): the pi supervisor's attach-time cap is the ONE
			// bound the re-attach storm cannot outgrow — the reap's
			// activity-keyed TTLs reset on every attach, so only a count
			// holds. The CRD's maxActiveSessions is the budget the
			// platform already advertises (the proxy adapter enforces it
			// adapter-side; this cap backs it inside the pod where the
			// children actually live — the storm rode the bridge's
			// subscribe path, which no adapter gate sees).
			{Name: "LLMSAFESPACES_PI_CHILD_CAP", Value: strconv.FormatInt(int64(workspace.Spec.MaxActiveSessions), 10)},

			// #1580: project the space's dev-preview state so agentd's
			// dev_preview_url MCP tool fails LOUD when the space disabled
			// it (the caller must distinguish disabled from broken) and
			// feature_status can report it with source=space. Explicit
			// false projects "false" — absence is reserved for the
			// one-pod-generation controller-skew case during upgrades.
			// (NetworkAccess is a nil-able pointer; unset = the CRD
			// default, false.)
			func() corev1.EnvVar {
				devPreview := false
				if workspace.Spec.NetworkAccess != nil {
					devPreview = workspace.Spec.NetworkAccess.DevPreview
				}
				return corev1.EnvVar{Name: "WORKSPACE_DEV_PREVIEW_ENABLED", Value: strconv.FormatBool(devPreview)}
			}(),

			// Epic 68 prerequisite fix: LLMSAFESPACE_API_URL must be set in the
			// main container so agentd's mcpDevPreviewURL can emit absolute
			// bootstrap links. Previously only set in the credential-setup init
			// container, causing relative links when agentd runs in the main
			// container, which breaks the frontend's dev-preview button parser.
			{Name: "LLMSAFESPACE_API_URL", Value: r.APIServiceURL},
			func() corev1.EnvVar {
				// #887 D5.1: file delivery keeps the admin-mux bearer out
				// of the environment opencode inherits (and hands to every
				// tool process via extendEnv). Env delivery survives only
				// for legacy Secrets predating the admin-token upsert.
				if adminTokenDistinct {
					return corev1.EnvVar{Name: "AGENTD_ADMIN_TOKEN_FILE", Value: "/sandbox-cfg/admin-token"}
				}
				return corev1.EnvVar{Name: "AGENTD_ADMIN_TOKEN", ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: passwordSecretName(workspace.Name),
						},
						Key: "password",
					},
				}}
			}(),
		}, append(toolParallelismEnv(requirements), r.UploadStaging.EnvVars()...)...),

		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/v1/readyz",
					Port: intstr.FromInt(agentd.AgentdAdminPort),
					HTTPHeaders: func() []corev1.HTTPHeader {
						if adminToken == "" {
							return nil
						}
						return []corev1.HTTPHeader{
							{Name: "Authorization", Value: "Bearer " + adminToken},
						}
					}(),
				},
			},
			// Design 0050 D4 (#892): probes detect death, never slowness.
			// readyz is now a kernel-level TCP-listener answer plus agentd
			// liveness — microseconds under any load — so this cadence is
			// safe even during CPU starvation (the 2026-08-15/16 incident
			// had readyz timing out on synchronous opencode HTTP and
			// dropping healthy pods). Budget 60s.
			InitialDelaySeconds: 2, PeriodSeconds: 5, TimeoutSeconds: 5, FailureThreshold: 12,
		},
		// StartupProbe (design 0050 D4): with readyz now cheap and
		// starvation-immune, this only needs to cover boot-to-listen of
		// opencode under a saturated 2-CPU quota (observed exceeding the
		// old 120s budget mid-churn, causing kubelet container kills).
		// period 5s × threshold 36 = 3-minute budget.
		StartupProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/v1/readyz",
					Port: intstr.FromInt(agentd.AgentdAdminPort),
					HTTPHeaders: func() []corev1.HTTPHeader {
						if adminToken == "" {
							return nil
						}
						return []corev1.HTTPHeader{
							{Name: "Authorization", Value: "Bearer " + adminToken},
						}
					}(),
				},
			},
			InitialDelaySeconds: 2, PeriodSeconds: 5, TimeoutSeconds: 3, FailureThreshold: 36,
		},
		LivenessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: "/v1/healthz",
					Port: intstr.FromInt(agentd.AgentdAdminPort),
				},
			},
			// healthz is process-only and lock-free (US-22.1) — safe under
			// starvation. Timeout 10s accommodates a throttled agentd;
			// threshold 8 × period 10s ≈ 80s grace before a real kill.
			InitialDelaySeconds: 15, PeriodSeconds: 10, TimeoutSeconds: 10, FailureThreshold: 8,
		},
		SecurityContext: &corev1.SecurityContext{
			ReadOnlyRootFilesystem:   &trueVal,
			RunAsNonRoot:             &trueVal,
			AllowPrivilegeEscalation: &falseVal,
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		VolumeMounts: []corev1.VolumeMount{
			// The workspace PVC contains three named subtrees via explicit subPaths:
			//   workspace/ — user workspace data, opencode.db
			//   home/      — symlinks to credential paths (plaintext lives in tmpfs)
			//   tmp/       — init scripts, package caches; NOT credentials (US-35.7)
			{Name: "workspace", MountPath: "/workspace", SubPath: "workspace"},
			{Name: "sandbox-cfg", MountPath: "/sandbox-cfg", ReadOnly: true},
			// US-35.7: sandbox-runtime is RW tmpfs for credential output files
			// (agent-config.json, secrets-env) and symlink targets for $HOME-relative
			// credential paths. Wiped on pod death — no plaintext on PVC at rest.
			{Name: "sandbox-runtime", MountPath: "/sandbox-runtime"},
			{Name: "workspace", MountPath: "/tmp", SubPath: "tmp"},
			{Name: "workspace", MountPath: "/home/sandbox", SubPath: "home"},
			// Design 0070 §2.4a: the exchange/ subPath — the board
			// payload exchange dir, the ONE PVC subtree mounted RW in
			// BOTH uid spaces (here in the runtime container for the
			// agent's write tool; RW in the agentd sidecar too — see
			// agentd_sidecar.go). In sidecar mode /workspace is RO to
			// the sidecar and /platform is uid-2000-exclusive, so
			// without this dir the 0070 auto-delete contract was
			// unsatisfiable (every payload call cleanup_warning'd
			// EROFS). Mounted in BOTH modes — the payload contract is
			// mode-uniform. Holds ONLY short-lived payload files.
			{Name: "workspace", MountPath: agentd.ExchangePath, SubPath: "exchange"},
			// #1758: the regenerable Go cache economy. Disk-backed
			// emptyDir (see the volume below) — GOCACHE/GOTMPDIR point
			// here via platformBaseEnv. SubPath mounts so both dirs
			// EXIST at container start: the go tool MkdirTemps INSIDE
			// GOTMPDIR (parent must exist) and never creates it.
			{Name: "build-cache", MountPath: "/sandbox-cache/go-build", SubPath: "go-build"},
			{Name: "build-cache", MountPath: "/sandbox-cache/gotmp", SubPath: "gotmp"},
		},
		Resources: requirements,
	}

	// Design 0053 §4.3: the base ENV block (mise homes, PATH, git layer)
	// is controller-injected post-strip. OPENCODE_* env names stay
	// behind the agent seam (supervisor) — containment per #942.
	mainContainer.Env = append(mainContainer.Env, platformBaseEnv()...)

	// #2420: the build-cache bound is DERIVED from the container's
	// memory limit — min(limit/4, ceiling) — so tmpfs cache growth
	// alone can never OOM the pod (buildCacheSizeLimitFor below).
	buildCacheSizeLimit := buildCacheSizeLimitFor(
		requirements.Limits[corev1.ResourceMemory], r.BuildCacheSizeLimit)

	volumes := []corev1.Volume{
		{Name: "workspace", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: workspace.Status.PVCName},
		}},
		// G15 (Epic 17): sandbox-cfg is tmpfs-backed (Memory medium) to
		// prevent plaintext secrets / session keys from touching node disk.
		// US-35.7: bumped from 4Mi to 32Mi for headroom on bootstrap secrets.json
		// with many providers.
		{Name: "sandbox-cfg", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: ptrQuantity("32Mi"),
		}}},
		// US-35.7: sandbox-runtime is RW tmpfs for credential OUTPUT files.
		// agent-config.json, secrets-env, and symlink targets for SSH/git/secrets/auth.json
		// live here. Wiped on pod death regardless of how it dies (SIGTERM, SIGKILL,
		// eviction) — no plaintext credential bytes persist on the PVC at rest.
		{Name: "sandbox-runtime", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: ptrQuantity("96Mi"),
		}}},
		// #1758 (the #1744 maintainer addendum): the regenerable Go
		// cache economy. Dies with the pod — correct for caches (a
		// persistent cache would reintroduce the PVC fill #1758
		// stopped). Since #2420 the emptyDir is MEMORY-backed tmpfs
		// (Medium: Memory) with a DERIVED SizeLimit — the disk-backed
		// 8Gi SizeLimit shape (the #1758 trade: "exceeding it evicts
		// the pod, which is the correct failure mode") killed pods
		// mid-turn in the 0.44.48–.51 window (issue #2420), two ways:
		// kubelet's per-volume ephemeral-storage eviction when GOCACHE
		// crossed the bound, and node-disk consumption feeding
		// kubelet's disk-pressure eviction (neighbors died too).
		// tmpfs re-grounds the bound's enforcement as ENOSPC — a cache
		// that crosses it fails the BUILD (regenerable, visible,
		// recoverable in-turn via a cache prune) while the POD stays
		// alive — and consumes no node disk, killing the pressure path
		// outright. Because tmpfs pages charge the container's memory
		// cgroup, the bound is derived min(memoryLimit/4, ceiling):
		// cache growth ALONE caps strictly below the OOM threshold, so
		// the naive Memory flip's third kill path (cgroup OOM) is
		// unreachable too (buildCacheSizeLimitFor below).
		{Name: "build-cache", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: &buildCacheSizeLimit,
		}}},
	}

	var initContainers []corev1.Container

	// Epic 42 / 26: inject relay baseURL so agentd can configure the opencode
	// provider to route free-tier inference through the self-hosted relay fleet
	// for IP distribution. Empty InferenceRelayURL (the chart default) leaves
	// the env var unset; agentd then no-ops the relay injector and opencode
	// calls https://opencode.ai/zen/v1 directly using its built-in `public` key.
	relayBaseURL := r.InferenceRelayURL

	// Design 0053 S3: the platform init containers (running the pinned
	// agentd image, platform_init.go) are the ONLY boot path — the bash
	// workspace-dirs and credential-setup inits are deleted with the
	// entrypoints. platform-init keeps FIRST position: it creates the
	// PVC subPath roots.
	//
	// Epic 69 US-69.2: the platform/ subPath (sessionstate cursor).
	// Single-container agentd (uid 1000) gets it from platform-init;
	// sidecar mode defers to the uid-2000 platform-dirs init below —
	// ownership must follow the writer.
	//
	// Design 0070 §2.4a: the exchange/ subPath (payload exchange dir)
	// follows the SAME create/skip discipline — except it is dual-rw
	// (0770 gid 1000) rather than uid-exclusive, and BOTH modes mount
	// it: single-container platform-init (uid 1000) creates it;
	// sidecar mode defers to the platform-dirs init alongside
	// platform/.
	platformFlag := "create"
	exchangeFlag := "create"
	if r.AgentdSidecarEnabled {
		platformFlag = "skip"
		exchangeFlag = "skip"
	}
	initContainers = append(initContainers, r.buildPlatformInit(relayBaseURL != "", platformFlag, exchangeFlag))
	if r.AgentdSidecarEnabled {
		initContainers = append(initContainers, r.buildPlatformDirsInit())
	}

	if relayBaseURL != "" {
		mainContainer.Env = append(mainContainer.Env,
			corev1.EnvVar{Name: "INFERENCE_RELAY_BASEURL", Value: relayBaseURL},
		)
	}

	// Bedrock-via-IRSA: AWS_REGION is a plain pod env var, not routed
	// through either harness's config/auth files (see BedrockRegion's
	// doc comment on WorkspaceReconciler for why). Both opencode's and
	// pi's native Bedrock providers read it from the process environment.
	if r.BedrockRegion != "" {
		mainContainer.Env = append(mainContainer.Env,
			corev1.EnvVar{Name: "AWS_REGION", Value: r.BedrockRegion},
		)
	}

	// Epic 66 Phase 1: deployment-wide preview-origin mode. Non-empty
	// PreviewOriginBaseDomain tells agentd's dev_preview_url tool to emit
	// the per-workspace-origin bootstrap URL. Empty leaves the env unset
	// and the tool stays in path-based mode.
	if r.PreviewOriginBaseDomain != "" {
		mainContainer.Env = append(mainContainer.Env,
			corev1.EnvVar{Name: "PREVIEW_ORIGIN_BASE_DOMAIN", Value: r.PreviewOriginBaseDomain},
		)
		// Epic 68 prerequisite: the main container also needs LLMSAFESPACE_API_URL
		// for agentd's mcpDevPreviewURL tool to construct absolute bootstrap links.
		// The value must be the externally reachable API origin (not the in-cluster
		// svc URL the init container gets). Derive using the same convention as
		// the preview handler's apiOrigin(): https://api.<baseDomain>.
		mainContainer.Env = append(mainContainer.Env,
			corev1.EnvVar{Name: "LLMSAFESPACE_API_URL", Value: "https://api." + r.PreviewOriginBaseDomain},
		)
	}

	// #1332: the dedicated public API origin for user-facing dev-preview
	// URLs, on whichever container runs agentd tooling. Wired for every
	// mode (path or origin) so the tool never has to fall back to the
	// possibly in-cluster LLMSAFESPACE_API_URL. Single-container mode
	// runs the tool in this container; sidecar mode wires the same env
	// in agentd_sidecar.go.
	if public := r.publicAPIURL(); public != "" {
		mainContainer.Env = append(mainContainer.Env,
			corev1.EnvVar{Name: "LLMSAFESPACE_API_PUBLIC_URL", Value: public},
		)
	}

	// Design 0072 (the workspace bus rollout): the bus env for the
	// SINGLE-CONTAINER topology — the main container's agentd process
	// (the main boot path) runs the notifier + eventbus consumer groups
	// and reads these. Sidecar mode: applyAgentdSidecar strips both
	// vars from this container (it becomes the uid-1000 supervisor; the
	// #887 D5.1 admin-token precedent) and wires them into the sidecar
	// container instead. Credentialess address + secretKeyRef password;
	// nil (no env) when unconfigured.
	mainContainer.Env = append(mainContainer.Env, r.eventbusEnv()...)
	// S8: the board.presenceV2 kill-switch for the main container's
	// agentd process (single-container mode). See boardPresenceEnv.
	mainContainer.Env = append(mainContainer.Env, r.boardPresenceEnv()...)

	// Workspace setup init (packages + initScript).
	if len(workspace.Spec.Packages) > 0 || workspace.Spec.InitScript != "" {
		initContainers = append(initContainers, buildWorkspaceSetupInit(workspace, runtimeImage))
	}

	// Credential setup: the platform subcommands from the pinned agentd
	// image; sidecar mode defers bootstrap+materialize to the sidecar's
	// boot phase (the sidecar is appended last by applyAgentdSidecar,
	// and its startup probe gates the main container on boot
	// completion — #857 ordering preserved).
	volumes = append(volumes, buildPasswordSecretVolume(workspace))
	volumes = append(volumes, buildBootstrapTokenVolume())
	if !r.AgentdSidecarEnabled {
		initContainers = append(initContainers,
			r.buildPlatformBootstrap(workspace),
			r.buildPlatformMaterialize(relayBaseURL))
		// US-70.3 (design 0052 §4.7): single-container agentd runs in the
		// main container (--supervise) and serves /v1/resync-secrets —
		// it must read a FRESH projected token for the pod's lifetime to
		// re-pull secrets. Read-only; AutomountServiceAccountToken stays
		// false (the explicit audience-scoped volume, not the default
		// automount). Sidecar mode does NOT mount it here — the sidecar
		// holds the mux and its own mount (§D1: no SA token in uid-1000
		// space).
		mainContainer.VolumeMounts = append(mainContainer.VolumeMounts, corev1.VolumeMount{
			Name:      "bootstrap-token",
			MountPath: "/var/run/bootstrap",
			ReadOnly:  true,
		})
		// US-70.3 validation B1: the single-container agentd serves
		// /v1/resync-secrets from the MAIN container, whose
		// bootstrapSecretsOut default is /sandbox-cfg/secrets.json — a
		// ReadOnly mount — so every changed-manifest resync failed its
		// batch write with 500. Relocate the resync batch file to the
		// RW /sandbox-runtime tmpfs (the same pod-scoped coordinate the
		// sidecar mode uses). Boot coherence is unchanged by design: the
		// platform-bootstrap init still writes /sandbox-cfg/secrets.json,
		// and a post-resync boot replays the reload cache (written by
		// applySecretsBatch) merged over the base — converged by
		// construction. Sidecar mode sets this env on the SIDECAR only.
		mainContainer.Env = append(mainContainer.Env, corev1.EnvVar{
			Name:  "LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT",
			Value: "/sandbox-runtime/rt/secrets.json",
		})
	}

	// Free-models ConfigMap volume (2026-06-23 cold-start optimization,
	// item #1a). Mounted optionally so a pod started before the
	// controller's first refresh — or on a cluster with the refresher
	// disabled — still boots cleanly. The credential-setup init script
	// copies the file if present; agentd's materialize subcommand reads
	// it to pre-render the relay-provider block in agent-config.json
	// before opencode starts, eliminating the in-pod opencode-restart
	// cycle that the legacy relay injector imposed.
	if relayBaseURL != "" {
		volumes = append(volumes, buildFreeModelsVolume())
	}

	// #863: pin the agentd image volume + RO mount + verify env pins.
	// No-op in legacy mode (AgentdImage empty).
	r.wireAgentdOverlay(&mainContainer, &volumes)

	// S5 (pi-scoping §6): the workspace's harness selects exactly ONE
	// overlay — opencode (design 0053 §4.2, byte-identical to the
	// pre-S5 unconditional wiring) or pi (design 0053 §5.4, the second
	// image at the same mount-point pattern). Harness-neutral overlay
	// state (agentd, above) stays unconditional.
	r.wireHarnessOverlay(workspace, &mainContainer, &volumes)

	// Epic 51 S51.1: Runtime class resolution. Per-workspace opt-out
	// (spec.runtimeClass) takes precedence; otherwise use the controller's
	// DefaultRuntimeClass (typically "gvisor" in production multi-tenant).
	// Empty string = runc (K8s default).
	runtimeClassName := r.DefaultRuntimeClass
	if workspace.Spec.RuntimeClass != nil {
		runtimeClassName = *workspace.Spec.RuntimeClass
	}

	// terminationGracePeriodSeconds (#761 — supersedes the 2026-06-23
	// perf-audit value of 5s).
	//
	// agentd's OUTER shutdown budget is serial in the worst case
	// (cmd/workspace-agentd/main.go runShutdown):
	//   1. HTTP server drain: 25s context — graceful drain of BOTH servers
	//      including live SSE connections (which never go idle on their
	//      own; this is exactly the in-flight-turn traffic #761 protects).
	//   2. Background-goroutine wait: 5s (bgWg).
	//   3. opencode child SIGTERM→SIGKILL: 5s (managed_process.go stop()).
	//      25 + 5 + 5 = 35s serial worst case.
	//
	// The old 5s value short-circuited this budget at stage 1: kubelet
	// SIGKILLed the pod while agentd was still draining in-flight HTTP/SSE
	// connections, destroying active LLM turns on every controller-initiated
	// deletion. The old comment's claim that "the only state on disk is the
	// workspace PVC" ignored in-flight streams and unflushed partial output.
	//
	// 40s = the 35s serial budget + 5s margin (process teardown, PID-1
	// signal latency). This is a worst-case bound only: kubelet reaps the
	// pod as soon as the containers exit, and measured idle shutdown is
	// ~2s, so suspend latency is unchanged in the common case.
	//
	// #1507: the SUSPEND path no longer defers behind busy sessions —
	// this grace IS the bounded graceful opencode termination (agentd's
	// drain runs inside it; expiry is the hard cut). The non-suspend
	// recycles (restart-gen, arch drift, self-heal) keep the
	// controller-side session drain (session_drain.go); this grace
	// remains their last-resort window too (node drains, kubectl
	// deletes). Operator-tunable via --workspace-termination-grace-
	// seconds; 0 keeps the 40s default (values below the serial budget
	// are rejected at controller startup — see main.go).
	terminationGrace := int64(40)
	// Defense-in-depth for the main() startup guard: a programmatically
	// set sub-36 value (tests, future callers) falls back to the default
	// rather than producing a pod whose grace truncates the budget.
	if r.WorkspaceTerminationGraceSeconds >= 36 {
		terminationGrace = r.WorkspaceTerminationGraceSeconds
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   workspace.Namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			InitContainers:                initContainers,
			Containers:                    []corev1.Container{mainContainer},
			Volumes:                       volumes,
			NodeSelector:                  buildNodeSelector(workspace),
			TerminationGracePeriodSeconds: &terminationGrace,
			// G17 (Epic 17): Sandbox pods MUST NOT automount the default
			// ServiceAccount token. The agent has no business calling the
			// K8s API; mounting the token only widens the blast radius for
			// a compromised sandbox. Without this, kubelet writes a JWT to
			// /var/run/secrets/kubernetes.io/serviceaccount/token that any
			// process inside the pod can read. See
			// `controller/internal/workspace/security_test.go` for the
			// regression that locks this in.
			//
			// Epic 35: the pod runs under the per-workspace SA
			// (workspace-<name>) so the projected SA token volume in the
			// init container is for the correct identity. AutomountServiceAccountToken
			// stays false — the projected token is an explicit volume mount
			// (init container only), not the default automount (which would
			// also appear in the main container).
			ServiceAccountName:           bootstrapSAName(workspace.Name),
			AutomountServiceAccountToken: &falseVal,
			// G22 (Epic 17 worklog 0088 RT-3.3): EnableServiceLinks
			// defaults to true in K8s, which materializes 30+
			// `<SVC>_SERVICE_HOST/PORT` env vars in the workspace
			// pod's PID-1 environ. This leaks namespace topology to
			// any process inside the sandbox (and to anyone who can
			// read /proc/PID/environ). Disable explicitly.
			EnableServiceLinks: &falseVal,
			SecurityContext:    buildPodSecurityContext(workspace),
		},
	}
	if runtimeClassName != "" {
		pod.Spec.RuntimeClassName = &runtimeClassName
	}

	// Epic 69 US-69.2: single-container mode mounts the platform/ subPath
	// in the main container (agentd runs there as uid 1000 — the design
	// 0055 documented weakening: file perms are crash-ambiguity protection
	// only; uid-1000 processes share the uid). Sidecar mode does NOT mount
	// it in uid-1000 space at all — mount topology is the integrity
	// control (the sidecar's own mount is added in agentd_sidecar.go).
	if !r.AgentdSidecarEnabled {
		if i := containerIndexByName(pod.Spec.Containers, mainContainerName); i >= 0 {
			pod.Spec.Containers[i].VolumeMounts = append(pod.Spec.Containers[i].VolumeMounts, corev1.VolumeMount{
				Name:      "workspace",
				MountPath: "/platform",
				SubPath:   "platform",
			})
		}
	}

	// Design 0051 US-2: native agentd sidecar + supervisor-mode main
	// container. No-op when the chart gate is off (default).
	r.applyAgentdSidecar(pod, workspace, adminToken)

	return pod, nil
}

// resourceRequirementsFor maps the Workspace's spec.resources to a
// corev1.ResourceRequirements block. Closes F1.2.3 (Epic 17): pre-fix
// the controller never applied the operator-supplied resource limits,
// so workspace pods ran without quota and could DoS the node.
//
// Behavior:
//   - If spec.resources is nil, fall back to a sane default (matches
//     the kubebuilder defaults documented on `WorkspaceSpec`):
//     500m CPU, 512Mi memory. This guarantees every workspace carries
//     at least basic limits even when the operator submits a minimal
//     YAML.
//   - ephemeral-storage is intentionally NOT set on the pod. The
//     workspace's writable surfaces (PVC subPaths for /workspace,
//     /home, /tmp; Memory-backed emptyDirs for /sandbox-cfg,
//     /sandbox-runtime and — since #2420 — /sandbox-cache) do not
//     count toward node ephemeral storage. The only node-disk consumer
//     is kubelet's container log files (kubelet already rotates them,
//     ~50 MiB per pod): #1758's build-cache emptyDir was the second
//     one (disk-backed, 8Gi SizeLimit, eviction-based enforcement),
//     but #2420 moved it to tmpfs with a derived SizeLimit after the
//     eviction-based shape killed pods mid-turn (issue #2420) —
//     tmpfs consumes no node disk, so a per-pod ephemeral limit would
//     bound ONLY the rotated logs while sweeping them into a
//     spurious-eviction trigger with nothing else. The decision record
//     (including the #1758 and #2420 amendments) lives in
//     docs/operator/storage.md "Why ephemeral-storage limits are not
//     set".
//   - Quantity parsing failures fall back to the default rather than
//     panicking. The CRD pattern + (future) webhook caps protect
//     against bad input; if both are bypassed (e.g. CRD validation
//     disabled cluster-wide), we degrade gracefully.

// toolParallelismEnv caps the parallelism of the build tools the agent
// spawns inside the workspace (design 0050 D7, #892). During the
// 2026-08-15/16 incident, `go`/`esbuild`/`tsc` children spun
// machine-sized thread pools inside a 2-CPU cgroup quota — pure
// oversubscription, which is what turned ordinary build load into
// hundreds of seconds of CFS stall and starved opencode's event loop past
// the (then-lethal) health timeouts. The cap matches the effective CPU
// limit so tool parallelism competes within the quota instead of
// thrashing against it. Values are inherited by every tool child via the
// environment; per-invocation flags the user or tool sets explicitly
// still win.
//
// The single lever is GOMAXPROCS. It caps `go build -p`, Go test
// parallelism, AND the esbuild CLI — esbuild is a Go binary, so its
// internal goroutine pool follows GOMAXPROCS transitively (the incident's
// `[esbuild]` zombies were the Go process). Design 0050's draft also
// named ESBUILD_WORKER_THREADS; review round 1 on #897 verified against
// esbuild's shipped source that the variable has no numeric semantics
// (only a "0"-disable check for the sync-API worker thread, of which
// there is exactly one) — it is a placebo and is deliberately NOT set.
// tsc-native and npm have no effective env knobs; they ride the quota
// like any other process.
func toolParallelismEnv(reqs corev1.ResourceRequirements) []corev1.EnvVar {
	cores := 1
	if lim, ok := reqs.Limits[corev1.ResourceCPU]; ok {
		milli := lim.MilliValue()
		if milli > 0 {
			cores = int((milli + 999) / 1000) // ceil; 500m→1, 2000m→2
		}
	}
	return []corev1.EnvVar{
		// Go: caps `go build -p` and GOMAXPROCS of go tool + test
		// binaries — and, transitively, the esbuild Go CLI.
		{Name: "GOMAXPROCS", Value: strconv.Itoa(cores)},
	}
}

func resourceRequirementsFor(workspace *v1.Workspace) corev1.ResourceRequirements {
	const (
		defaultCPU    = "500m"
		defaultMemory = "512Mi"
		burstFactor   = 4
	)
	cpu := defaultCPU
	memory := defaultMemory
	cpuLimit := ""
	memoryLimit := ""
	if r := workspace.Spec.Resources; r != nil {
		if r.CPU != "" {
			cpu = r.CPU
		}
		if r.Memory != "" {
			memory = r.Memory
		}
		cpuLimit = r.CPULimit
		memoryLimit = r.MemoryLimit
	}
	parseOrDefault := func(s, fallback string) resource.Quantity {
		if q, err := resource.ParseQuantity(s); err == nil {
			return q
		}
		return resource.MustParse(fallback)
	}

	cpuReq := parseOrDefault(cpu, defaultCPU)
	memReq := parseOrDefault(memory, defaultMemory)

	// CPU limit: explicit > 4× request
	var cpuLim resource.Quantity
	if cpuLimit != "" {
		if q, err := resource.ParseQuantity(cpuLimit); err == nil {
			cpuLim = q
		} else {
			cpuLim = multiplyQuantity(cpuReq, burstFactor)
		}
	} else {
		cpuLim = multiplyQuantity(cpuReq, burstFactor)
	}

	// Memory limit: explicit > 4× request
	var memLim resource.Quantity
	if memoryLimit != "" {
		if q, err := resource.ParseQuantity(memoryLimit); err == nil {
			memLim = q
		} else {
			memLim = multiplyQuantity(memReq, burstFactor)
		}
	} else {
		memLim = multiplyQuantity(memReq, burstFactor)
	}

	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    cpuReq,
			corev1.ResourceMemory: memReq,
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    cpuLim,
			corev1.ResourceMemory: memLim,
		},
	}
}

// buildCacheSizeLimitFor (#2420) derives the build-cache tmpfs bound
// from the workspace container's memory limit: min(limit/4, ceiling).
//
// The fraction is the invariant's engine. tmpfs pages charge the
// container's memory cgroup, so an UN-derived tmpfs SizeLimit would
// just move #2420's kill from kubelet eviction to cgroup OOM: a cache
// crossing the bound must fail the BUILD (ENOSPC — regenerable,
// visible, recoverable in-turn), never the POD. Capping the tmpfs at
// limit/4 keeps cache growth ALONE (without toolchain RSS) strictly
// below the OOM threshold with a 4x margin, and scales the cache with
// the memory the pod already reserved — a 2Gi-limit workspace gets a
// 512Mi cache, a 64Gi-limit lane gets the 8Gi ceiling.
//
// The ceiling (default 8Gi — the #1758 addendum's bound, kept as the
// fleet-wide RAM ceiling) caps big-memory pods: a 64Gi lane would
// otherwise reserve a 16Gi tmpfs it never needs.
//
// The operator knob (--workspace-build-cache-size-limit /
// controller.workspaceBuildCacheSizeLimit) overrides the CEILING only —
// it can lower the bound but never lift it past the fraction, so the
// #2420 invariant is not dialable away. An empty or unparseable value
// falls back to the default ceiling (degrade gracefully, matching
// resourceRequirementsFor's parse discipline).
func buildCacheSizeLimitFor(memLimit resource.Quantity, ceiling string) resource.Quantity {
	const defaultCeiling = "8Gi"
	parse := func(s string) (resource.Quantity, bool) {
		q, err := resource.ParseQuantity(s)
		return q, err == nil
	}
	ceil := resource.MustParse(defaultCeiling)
	if ceiling != "" {
		if q, ok := parse(ceiling); ok {
			ceil = q
		}
	}
	// The fraction arm: memoryLimit/4, binary units (the tmpfs cap is
	// memory, so BinarySI matches the limit's format family).
	fraction := resource.NewQuantity(memLimit.Value()/4, resource.BinarySI)
	if fraction.Cmp(ceil) <= 0 {
		return *fraction
	}
	return ceil
}

func multiplyQuantity(q resource.Quantity, factor int64) resource.Quantity {
	if q.Format == resource.DecimalSI {
		return *resource.NewMilliQuantity(q.MilliValue()*factor, resource.DecimalSI)
	}
	return *resource.NewQuantity(q.Value()*factor, q.Format)
}

func buildPodSecurityContext(workspace *v1.Workspace) *corev1.PodSecurityContext {
	runAsUser := int64(1000)
	runAsGroup := int64(1000)
	fsGroupChangeOnRootMismatch := corev1.FSGroupChangeOnRootMismatch
	runAsNonRoot := true
	if psc := workspace.Spec.PodSecurityContext; psc != nil {
		if psc.RunAsUser != 0 {
			runAsUser = psc.RunAsUser
		}
		if psc.RunAsGroup != 0 {
			runAsGroup = psc.RunAsGroup
		}
	}
	return &corev1.PodSecurityContext{
		RunAsUser:  &runAsUser,
		RunAsGroup: &runAsGroup,
		FSGroup:    &runAsGroup,
		// Without OnRootMismatch, kubelet defaults to "Always" and
		// recursively chowns the ENTIRE PVC on every pod start — even
		// when ownership already matches. Workspace PVCs accumulate
		// hundreds of thousands of files, so every suspend/resume and
		// restart paid minutes of chown. OnRootMismatch skips the
		// recursion when the volume root already has the right group.
		FSGroupChangePolicy: &fsGroupChangeOnRootMismatch,
		// G44: pod-level RunAsNonRoot is defense-in-depth. Every
		// container today sets RunAsNonRoot: &trueVal explicitly (line
		// 151 for main, lines 595/621/671 for init containers), but a
		// future sidecar added without its own SecurityContext would
		// inherit the pod default. Setting it at the pod level ensures
		// that default is non-root, matching the container-level
		// guarantee. The kubelet enforces RunAsNonRoot by refusing to
		// start any container that resolves to UID 0, so this is a
		// hard fail at admission rather than a runtime surprise.
		RunAsNonRoot: &runAsNonRoot,
		// G24 (Epic 17 worklog 0088 RT-3.7): RuntimeDefault seccomp
		// profile blocks dangerous syscalls (unshare/clone/keyctl/
		// ptrace/etc.) at the kernel level. Defense-in-depth — cap-
		// drop ALL + NoNewPrivs:1 already EPERM these, but
		// RuntimeDefault hardens the boundary further at zero cost.
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

func buildNodeSelector(workspace *v1.Workspace) map[string]string {
	arch := workspace.Spec.Architecture
	if arch == "" {
		arch = "amd64"
	}
	return map[string]string{
		"kubernetes.io/arch": arch,
	}
}

// mainContainerName is the workspace (opencode) container's name.
const mainContainerName = "workspace"

// containerIndexByName returns the index of the named container, or -1.
func containerIndexByName(containers []corev1.Container, name string) int {
	for i := range containers {
		if containers[i].Name == name {
			return i
		}
	}
	return -1
}

// buildFreeModelsVolume returns the volume spec for the cluster-wide
// free-models ConfigMap (2026-06-23 cold-start optimization, item #1a).
// The credential-setup init container mounts it at /mnt/freemodels and
// copies models.json into /sandbox-cfg/ so agentd's materialize
// subcommand can read it before opencode boots.
//
// Optional: true is critical — pods can be created before the
// controller's free-models refresher runs its first fetch (e.g.
// immediately after a fresh install), and the refresher can be
// disabled entirely via --enable-free-models-refresher=false. In
// either case, kubelet skips the mount silently and the credential-setup
// init script's `if [ -f ... ]` guard finds no file. agentd's
// materialize subcommand then falls back to the legacy in-pod
// relay-injector path (Phase D will short-circuit when this file IS
// present).
func buildFreeModelsVolume() corev1.Volume {
	optionalTrue := true
	return corev1.Volume{
		Name: "free-models",
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: freemodels.ConfigMapName,
				},
				Optional: &optionalTrue,
			},
		},
	}
}

func buildWorkspaceSetupInit(workspace *v1.Workspace, runtimeImage string) corev1.Container {
	trueVal := true
	falseVal := false
	return corev1.Container{
		Name:    "workspace-setup",
		Image:   runtimeImage,
		Command: []string{"/bin/sh", "-c", buildWorkspaceSetupScript(workspace)},
		// Design 0053 §4.3: package installs resolve mise/apt from the
		// relocated ENV block — the base image no longer carries it.
		Env: platformBaseEnv(),
		VolumeMounts: []corev1.VolumeMount{
			{Name: "workspace", MountPath: "/workspace", SubPath: "workspace"},
			{Name: "workspace", MountPath: "/tmp", SubPath: "tmp"},
			// #1758: the init's package installs (go install et al)
			// hit GOCACHE too, and this container's root filesystem is
			// READ-ONLY — without the mount the tool cannot create the
			// cache dir and every Go package install fails.
			{Name: "build-cache", MountPath: "/sandbox-cache/go-build", SubPath: "go-build"},
			{Name: "build-cache", MountPath: "/sandbox-cache/gotmp", SubPath: "gotmp"},
		},
		SecurityContext: &corev1.SecurityContext{
			ReadOnlyRootFilesystem:   &trueVal,
			RunAsNonRoot:             &trueVal,
			AllowPrivilegeEscalation: &falseVal,
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
}

// shellQuoteSingle wraps an argument in POSIX single quotes, escaping
// any embedded single-quote bytes via the standard `'\”` pattern.
// The result is safe to pass to /bin/sh as a single positional
// argument: nothing inside the quotes is interpreted by the shell.
//
// Closes F1.2.5 (Epic 17): pre-fix the controller did
//
//	args += " " + req
//	script += "pip install --target=... " + args
//
// which let an adversarial requirement string contain shell
// metacharacters (`;`, `|`, `\“, `$()`) and break out of the pip
// invocation. Post-fix every requirement is wrapped in single quotes,
// so the only thing pip / npm / go install ever sees is the literal
// requirement bytes — which they will reject as a parse error if
// adversarial. Defense in depth: the admission webhook also rejects
// these payloads at CREATE/UPDATE.
func shellQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func buildWorkspaceSetupScript(ws *v1.Workspace) string {
	script := "#!/bin/sh\nset -e\nmkdir -p /workspace/packages\n"
	for _, pkgSet := range ws.Spec.Packages {
		if len(pkgSet.Requirements) == 0 {
			continue
		}
		args := ""
		for _, req := range pkgSet.Requirements {
			args += " " + shellQuoteSingle(req)
		}
		rt := pkgSet.Runtime
		// `--` after the package-manager flags terminates argv parsing,
		// so even if a requirement somehow starts with `-` (admission
		// is normally blocking that), the package manager will treat
		// it as a positional argument and reject it as an unknown
		// package name rather than parsing it as a flag (RCE class —
		// see worklog 0098 / F1.2.5 validator pass 2).
		switch {
		case len(rt) >= 6 && rt[:6] == "nodejs":
			script += "cd /workspace/packages && npm install --" + args + "\n"
		case len(rt) >= 2 && rt[:2] == "go":
			for _, req := range pkgSet.Requirements {
				// `go install` does not support `--`; we rely on the
				// admission webhook + shellQuoteSingle. The webhook
				// rejects leading `-` and URL-shaped strings.
				script += "cd /workspace/packages && go install " + shellQuoteSingle(req) + "\n"
			}
		default:
			script += "pip install --target=/workspace/packages --" + args + "\n"
		}
	}
	if ws.Spec.InitScript != "" {
		// InitScript is ALREADY a multi-line shell payload deliberately
		// authored by the workspace owner. We do NOT shell-quote it (it
		// is meant to BE a script). The here-document delimiter
		// `INITSCRIPT` is literal-quoted so embedded $variables and
		// $(commands) are preserved verbatim. F1.2.5 explicitly does
		// NOT cover InitScript — that is by design a code-execution
		// surface.
		script += "cat > /tmp/init-script.sh << 'INITSCRIPT'\n"
		script += ws.Spec.InitScript + "\n"
		script += "INITSCRIPT\n"
		script += "chmod +x /tmp/init-script.sh\n"
		script += "/tmp/init-script.sh\n"
	}
	return script
}

// --- Setup ---
