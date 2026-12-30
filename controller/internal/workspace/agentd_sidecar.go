// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// agentd_sidecar.go — US-2 (design 0051 §D1/§4a): native-sidecar split.
//
// When AgentdSidecarEnabled, buildPod appends an `agentd` native sidecar
// (init container with restartPolicy Always — KEP-753, chart floor 1.35)
// running the SAME digest-pinned agentd image (#863: single-artifact
// provenance) with `--sidecar`, at uid 2000 / gid 1000 (gid 1000 = the
// workspace group: shared-file reads across the split stay possible).
//
// Ordering (the #857 stamp-before-opencode-reads guarantee): the sidecar
// is the LAST init container, after credential-setup's materialize. A
// native sidecar's startup probe gates the main container — opencode
// starts only after the sidecar is serving, and the sidecar serves only
// after ensureBootAgentConfig stamped the platform blocks (the stamp is
// synchronous before its muxes). Net effect: opencode's first config
// read observes the completed config, exactly as in single-container
// mode where main() stamps before startManagedProcess.
//
// Credentials cross via the sidecar's own ENV (uid-2000 space): the
// 0600/0400 uid-1000 files under /sandbox-cfg are unreadable cross-uid.
// Env delivery is safe in THIS container because the sidecar spawns no
// children — the no-env rule exists for opencode's env inheritance, which
// does not apply here. US-3 swaps the password key for the distinct
// agentdPassword; US-2 keeps the workspace password.

import (
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

const (
	agentdSidecarContainerName = "agentd"
	// SidecarRestartMarkerEnv wires LLMSAFESPACES_RESTART_MARKER_PATH on
	// both containers so the sidecar's and the supervisor's marker writes
	// land on one cross-uid-readable file (0640 + shared gid 1000).
	SidecarRestartMarkerEnv = agentd.SidecarRestartMarkerPath
)

// US-4b (design 0051 §D1 amendment, owner ruling 2026-08-21): stores
// split by CONSUMER. Two new Memory-medium emptyDirs; all relocations are
// sidecar-mode env overrides — the single-container pod spec never
// references any of these paths.
const (
	agentdConfigVolumeName  = "agentd-config"
	agentdSecretsVolumeName = "agentd-secrets"

	agentdConfigMountPath  = "/agentd-config"
	agentdSecretsMountPath = "/agentd-secrets"

	// agentdTmpVolumeName is the sidecar's private writable /tmp. The
	// sidecar's root filesystem is read-only and nothing else backs
	// os.TempDir() there, so every TempDir consumer hit EROFS — the
	// session authority's degraded-mode fallback included ("mkdir /tmp:
	// read-only file system", the 2026-12-27 canary), turning a
	// recoverable non-durable-seq boot into a disabled module.
	// Memory medium, small: scratch only — durable state is on the
	// platform/ subPath. Never mounted in the uid-1000 container.
	agentdTmpVolumeName = "agentd-tmp"

	// S5 pi harness: the shared agent-dir volume — BOTH containers mount
	// it RW (the sidecar's ConfigWriter renders models.json/mcp.json/
	// SYSTEM.md here; the supervise-pi children read AND write it — pi
	// keeps its own state under PI_CODING_AGENT_DIR). Memory medium,
	// config-sized: the platform-rendered files are reproducible every
	// boot, and pi's own agent-dir writes (mcp-auth.json class) are
	// documented as pod-lifetime state — sessions persist on the PVC
	// (/workspace/pi-sessions), the agent dir does not need to. pi's npm
	// package root is NOT here: the supervisor links it onto the PVC
	// (piAgentStateDirPath) — package installs outgrow a config-sized
	// tmpfs.
	piAgentDirVolumeName = "pi-agent-dir"
	piAgentDirMountPath  = "/pi-agent"
	// PiAgentDirEnvName is the shared coordinate BOTH agentd processes
	// read (the sidecar's writer target; the supervisor passes it to
	// every child as PI_CODING_AGENT_DIR via its spawn config).
	PiAgentDirEnvName = agentd.EnvPiAgentDir

	// PiAgentStateDirEnvName / piAgentStateDirPath: the PVC-backed home
	// directory the supervisor relocates /pi-agent/npm into (main
	// container only — the sidecar never installs packages).
	PiAgentStateDirEnvName = agentd.EnvPiAgentStateDir
	piAgentStateDirPath    = "/home/sandbox/.cache/pi-agent"
	// agentConfigTargetDirEnvName arms the symlink-delivery layer (the
	// 2026-12-13 orchestrator-incident fix) on the one harness whose
	// config dir is user-writable: the pi agent dir (world-writable
	// sticky tmpfs shared by both containers). The agentd sidecar
	// resolves LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR (cmd/workspace-
	// agentd/agent_config_delivery.go) — its writer then renders ONLY
	// the sidecar-owned targets and the harness paths become links.
	agentConfigTargetDirEnvName = "LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR"

	// agent-config.json + allowed-dirs.json: RW sidecar (the ConfigWriter
	// owns every write), RO workspace container — integrity is a mount
	// fact (V3: rename-over impossible from uid-1000 space).
	sidecarAgentConfigPath = agentdConfigMountPath + "/agent-config.json"
	sidecarAllowedDirsPath = agentdConfigMountPath + "/allowed-dirs.json"

	// secrets-env, admin-prompt.md: sidecar-ONLY
	// volume, never mounted in the workspace container (V2: absent from
	// uid-1000 space by mount topology; env crosses via spawn_env only).
	sidecarSecretsEnvPath  = agentdSecretsMountPath + "/secrets-env"
	sidecarAdminPromptPath = agentdSecretsMountPath + "/admin-prompt.md"
)

// ValidateAgentdSidecar is the exported startup guard used by controller
// main. Wraps validateAgentdSidecarConfig.
func ValidateAgentdSidecar(sidecarEnabled bool, agentdImage string) error {
	return validateAgentdSidecarConfig(sidecarEnabled, agentdImage)
}

// validateAgentdSidecarConfig enforces the startup contract: the sidecar
// runs the delivery image, so enabling the split without #863 delivery
// configured is a startup error, not a runtime pod failure.
func validateAgentdSidecarConfig(sidecarEnabled bool, agentdImage string) error {
	if !sidecarEnabled {
		return nil
	}
	if agentdImage == "" {
		return fmt.Errorf("agentdSidecar: --agentd-sidecar requires --agentd-image (the sidecar runs the digest-pinned delivery artifact; baked-in delivery cannot supply the second container)")
	}
	return nil
}

// buildAgentdSidecarContainer returns the native sidecar container.
// adminToken is the resolved admin-mux bearer (empty when the Secret
// predates the #933 upsert): the readiness probe must carry it because
// the sidecar's /v1/readyz is bearer-gated whenever the token exists.
// Called only when AgentdSidecarEnabled (validated at startup).
// eventbusEnv renders the design-0072 bus env for the agentd process
// that consumes it. The MAIN container append (pod_builder.go) serves
// SINGLE-CONTAINER mode — the main agentd server runs the notifier +
// bus consumers there. In SIDECAR mode that container is re-pointed to
// the uid-1000 supervise-opencode supervisor, which must NEVER carry
// these: applyAgentdSidecar strips both vars (the #887 D5.1 /
// admin-token precedent — the supervisor seeds opencode's spawn env
// from os.Environ(), and every tool child could printenv the
// DEPLOYMENT-WIDE bus password); the sidecar container gets them
// instead via buildAgentdSidecarContainer below. AGENTD_EVENTBUS_ADDR
// is the credentialess plain value (pod specs are readable — the
// controller refuses userinfo at boot); AGENTD_EVENTBUS_PASSWORD rides
// a secretKeyRef to the platform credentials secret. Nil when the bus
// is unconfigured — no eventbus env at all, the dormant pre-0072
// posture.
func (r *WorkspaceReconciler) eventbusEnv() []corev1.EnvVar {
	if r.EventbusAddr == "" {
		return nil
	}
	env := []corev1.EnvVar{{Name: "AGENTD_EVENTBUS_ADDR", Value: r.EventbusAddr}}
	if r.EventbusPasswordSecretName != "" {
		env = append(env, corev1.EnvVar{Name: "AGENTD_EVENTBUS_PASSWORD", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: r.EventbusPasswordSecretName},
				Key:                  r.EventbusPasswordSecretKey,
			},
		}})
	}
	return env
}

// boardPresenceEnv renders the board.presenceV2 kill-switch for the
// agentd process (S8, settings audit F23 / 05 §4 X9). Nil when the switch
// is ON (agentd defaults ON when the env is unset), so the default pod
// spec is unchanged. When OFF it is appended to BOTH the main container
// (single-container mode: agentd runs there; sidecar mode: harmless — a
// non-secret bool, so unlike the bus env it is not stripped) and the
// agentd sidecar container.
func (r *WorkspaceReconciler) boardPresenceEnv() []corev1.EnvVar {
	if !r.BoardPresenceV2Disabled {
		return nil
	}
	return []corev1.EnvVar{{Name: "LLMSAFESPACES_BOARD_PRESENCEV2", Value: "false"}}
}

func (r *WorkspaceReconciler) buildAgentdSidecarContainer(workspace *v1.Workspace, adminToken string) corev1.Container {
	trueVal := true
	falseVal := false
	uid2000 := int64(2000)
	gid1000 := int64(1000)

	env := []corev1.EnvVar{
		{Name: "WORKSPACE_ID", Value: workspace.Name},
		// Credentials via env only — uid-2000 space (see file header).
		{Name: "AGENTD_SIDECAR_PASSWORD", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecretName(workspace.Name)},
				Key:                  "password",
			},
		}},
		{Name: "AGENTD_ADMIN_TOKEN", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecretName(workspace.Name)},
				Key:                  "admin-token",
			},
		}},
		// US-3 (§D1 per-endpoint table): the control-plane Basic secret —
		// resync-secrets, agent/reload, workflow/* accept this OR the
		// workspace password (mixed-generation window). Delivered env-only
		// to the SIDECAR (uid-2000 space, no child inherits it); the main
		// container is deliberately NOT wired — this secret must never
		// exist in uid-1000 space. Upsert-once in ensurePasswordSecret
		// guarantees the key before any sidecar build (Q3).
		{Name: "AGENTD_CONTROL_PLANE_PASSWORD", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecretName(workspace.Name)},
				Key:                  "agentdPassword",
			},
		}},
		// Shared restart-reason marker (cross-uid file, 0640, gid 1000).
		{Name: "LLMSAFESPACES_RESTART_MARKER_PATH", Value: SidecarRestartMarkerEnv},
		// auth.json discovery must match the main container's XDG home.
		{Name: "XDG_DATA_HOME", Value: "/workspace/.local"},
		// US-4b store relocations — the sidecar's writers/readers target
		// the consumer-split volumes (see the const block above). Every
		// one of these env overrides defaults to the /sandbox-runtime
		// coordinate in the agentd binary, so an env-less sidecar (local
		// dev, older controller) keeps the legacy layout.
		{Name: "LLMSAFESPACES_AGENT_CONFIG_PATH", Value: sidecarAgentConfigPath},
		{Name: "LLMSAFESPACES_ALLOWED_DIRS_PATH", Value: sidecarAllowedDirsPath},
		{Name: "LLMSAFESPACES_SECRETS_ENV_PATH", Value: sidecarSecretsEnvPath},
		{Name: "LLMSAFESPACES_ADMIN_PROMPT_PATH", Value: sidecarAdminPromptPath},
		// rt/* is tool-consumed (class C) but re-materialized by THIS
		// uid-2000 process on every reload: files land 0640 / dirs 0770
		// so uid-1000 tools (shared gid 1000) keep reading them.
		{Name: "LLMSAFESPACES_CROSS_UID_FILES", Value: "1"},
		// Design 0051 sidecar migration step 1: the sidecar's boot phase
		// (sidecar_boot.go) runs bootstrap+materialize before the muxes
		// serve — it needs the API coordinate, and a writable enricher
		// cache OUTSIDE the PVC home (the sidecar does not mount
		// /home/sandbox; /sandbox-runtime is its own RW tmpfs).
		{Name: "LLMSAFESPACE_API_URL", Value: r.APIServiceURL},
		{Name: "LLMSAFESPACES_ENRICHER_CACHE_DIR", Value: "/sandbox-runtime/enricher-cache"},
		// US-70.3: the batch-file coordinate shared by the sidecar's boot
		// pull and its resync endpoint — relocated off /sandbox-cfg (RO
		// here) to the pod-scoped tmpfs, matching sidecarSecretsOutPath
		// in cmd/workspace-agentd/sidecar_boot.go.
		{Name: "LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT", Value: "/sandbox-runtime/rt/secrets.json"},
	}
	// S5 (pi-scoping §6): tell the sidecar which harness this pod
	// runs — its statusz sessions/busy derivation and capability
	// report branch on it (opencode = HTTP+SSE against the harness
	// port; pi = the supervise-pi control-socket snapshot). Omitted
	// for opencode (the default): absent = opencode, the
	// mixed-fleet-compatible encoding that keeps default pod specs
	// byte-identical (the golden diff pins it).
	var harnessMounts []corev1.VolumeMount
	if h := workspaceHarness(workspace); h != v1.HarnessOpencode {
		env = append(env, corev1.EnvVar{Name: agentd.EnvAgentdHarness, Value: string(h)})
		// pi: the shared agent-dir mount (RW — the ConfigWriter renders
		// the pi config surface here) + the coordinate the writer reads.
		if h == v1.HarnessPi {
			env = append(env, corev1.EnvVar{Name: PiAgentDirEnvName, Value: piAgentDirMountPath})
			// 2026-12-13 (tsk-leisure-railroad-sings, symlink delivery):
			// the pi leg's agent-config render target — the sidecar-owned
			// uid-2000 dir under the pod-scoped tmpfs whose render targets
			// the /pi-agent links point at. The harness config paths in the
			// world-writable sticky shared dir become SYMLINKS, so the
			// writer's Apply never unlinks/renames inside the
			// user-writable dir — the exact integrity-by-mount fact the
			// opencode leg has via /agentd-config (sidecar-RW /
			// workspace-RO), expressed where a mount boundary cannot be
			// drawn (BOTH containers need the dir RW: the sidecar writes
			// the config, the supervise-pi children write their own state
			// beside it). 2770 + the pod's shared gid 1000: BOTH render
			// sides write (the sidecar at boot, the uid-1000 supervisor's
			// runtime re-renders), the user can never write the targets.
			// The LINKS themselves are created by the uid-1000 SUPERVISOR
			// (the main container's env carries the same coordinate —
			// fs.protected_symlinks makes a uid-2000-owned link in the
			// sticky world-writable dir unfollowable by the harness's
			// uid; the 0.44.47 models incident): this sidecar DEFERS
			// link creation (the store's deferred mode).
			env = append(env, corev1.EnvVar{
				Name:  agentConfigTargetDirEnvName,
				Value: "/sandbox-runtime/agent-config/pi",
			})
			harnessMounts = append(harnessMounts, corev1.VolumeMount{
				Name: piAgentDirVolumeName, MountPath: piAgentDirMountPath,
			})
		}
	}
	// Design 0072 (the workspace bus rollout): see eventbusEnv — shared
	// with the main container (#1332 convention: both modes wired
	// explicitly).
	env = append(env, r.eventbusEnv()...)
	// S8: the board.presenceV2 kill-switch (see boardPresenceEnv).
	env = append(env, r.boardPresenceEnv()...)
	// #2585: the provider deadlines (see providerDeadlineEnv).
	env = append(env, r.providerDeadlineEnv()...)
	// #1332: the dev_preview_url MCP tool runs in THIS container in
	// sidecar mode. LLMSAFESPACE_API_URL above is the in-cluster svc
	// coordinate the boot phase requires — user-facing URLs must come
	// from the dedicated public origin instead. The preview-origin base
	// domain rides along so origin mode (bootstrap URL → per-workspace
	// preview origin) works from the sidecar exactly as it does from
	// the main container. #1580: the space's dev-preview state rides
	// along too (the tool fails loud on disabled; feature_status
	// reports it) — same projection the main container gets.
	if public := r.publicAPIURL(); public != "" {
		env = append(env, corev1.EnvVar{Name: "LLMSAFESPACE_API_PUBLIC_URL", Value: public})
	}
	if r.PreviewOriginBaseDomain != "" {
		env = append(env, corev1.EnvVar{Name: "PREVIEW_ORIGIN_BASE_DOMAIN", Value: r.PreviewOriginBaseDomain})
	}
	// Bedrock-via-IRSA: same plain pod env var as the single-container
	// path in pod_builder.go — see BedrockRegion's doc comment.
	if r.BedrockRegion != "" {
		env = append(env, corev1.EnvVar{Name: "AWS_REGION", Value: r.BedrockRegion})
	}
	env = append(env, corev1.EnvVar{Name: "WORKSPACE_DEV_PREVIEW_ENABLED", Value: strconv.FormatBool(workspace.Spec.NetworkAccess != nil && workspace.Spec.NetworkAccess.DevPreview)})
	if r.InferenceRelayURL != "" {
		env = append(env, corev1.EnvVar{Name: "INFERENCE_RELAY_BASEURL", Value: r.InferenceRelayURL})
	}
	// Design 0060 PR 2.5: the upload-staging knobs this sidecar's
	// staging leg consumes (admission + stage + the apply client). Zero
	// config = no env = agentd defaults.
	env = append(env, r.UploadStaging.EnvVars()...)

	return corev1.Container{
		Name:           agentdSidecarContainerName,
		Image:          r.AgentdImage,
		Command:        []string{agentdMountPath + agentdBinaryRelPath, "--sidecar"},
		RestartPolicy:  &alwaysRestart,
		Env:            env,
		StartupProbe:   sidecarBootProbe(),
		LivenessProbe:  sidecarLivenessProbe(),
		ReadinessProbe: sidecarReadinessProbe(adminToken),
		SecurityContext: &corev1.SecurityContext{
			ReadOnlyRootFilesystem:   &trueVal,
			RunAsNonRoot:             &trueVal,
			RunAsUser:                &uid2000,
			RunAsGroup:               &gid1000,
			AllowPrivilegeEscalation: &falseVal,
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		VolumeMounts: append([]corev1.VolumeMount{
			{Name: "agentd", MountPath: agentdMountPath, ReadOnly: true},
			{Name: "sandbox-cfg", MountPath: "/sandbox-cfg", ReadOnly: true},
			{Name: "sandbox-runtime", MountPath: "/sandbox-runtime"},
			{Name: "workspace", MountPath: agentd.WorkspacePath, SubPath: "workspace", ReadOnly: true},
			// Epic 69 US-69.2: the platform/ subPath — the sessionstate seq
			// cursor (+ ledger at S2). RW in the SIDECAR only (uid 2000 owns
			// it — created by the platform-dirs init); never mounted in the
			// workspace container's uid-1000 space (mount-topology integrity,
			// design 0055 M2).
			{Name: "workspace", MountPath: "/platform", SubPath: "platform"},
			// Design 0070 §2.4a: the exchange/ subPath — the board payload
			// exchange dir, the ONE PVC subtree RW in BOTH uid spaces (the
			// runtime container mounts it too — pod_builder.go). The design
			// 0070 auto-cleanup hook unlinks consumed payload files here;
			// before this dir existed every payload call cleanup_warning'd
			// EROFS (the workspace mount above is ReadOnly BY DESIGN — this
			// is the purpose-scoped carve-out, NOT a weakening of it: the
			// dir holds only short-lived payload files, created mode 0770
			// gid 1000 by the platform-dirs init so both uids share it).
			{Name: "workspace", MountPath: agentd.ExchangePath, SubPath: "exchange"},
			// US-4b: both new volumes RW — the ConfigWriter and the
			// reload handler write here; the workspace container gets
			// agentd-config RO and NEVER agentd-secrets.
			{Name: agentdConfigVolumeName, MountPath: agentdConfigMountPath},
			{Name: agentdSecretsVolumeName, MountPath: agentdSecretsMountPath},
			// Design 0051 sidecar migration step 1: the sidecar's boot
			// phase performs bootstrap; the projected SA token mounts here
			// (sidecar mode has no platform-bootstrap init container).
			{Name: "bootstrap-token", MountPath: "/var/run/bootstrap", ReadOnly: true},
			// Private writable scratch (agentdTmpVolumeName).
			{Name: agentdTmpVolumeName, MountPath: "/tmp"},
		}, harnessMounts...),
	}
}

// alwaysRestart is the KEP-753 marker making an init container a native
// sidecar: it stays running for the pod's lifetime and does not gate
// later init containers on EXIT — the startup probe below does the
// gating instead.
var alwaysRestart = corev1.ContainerRestartPolicyAlways

// sidecarBootProbe is the #857 ordering gate: the main container cannot
// start until the sidecar answers healthz, and the sidecar answers only
// after the boot-time agent-config stamp. Budget mirrors the main
// container's startup probe (5s × 36 = 3min) — the stamp reads files on
// tmpfs and is fast, but the sidecar image pull counts against this on a
// cold node.
func sidecarBootProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/v1/healthz",
				Port: intstr.FromInt(agentd.AgentdAdminPort),
			},
		},
		InitialDelaySeconds: 2, PeriodSeconds: 5, TimeoutSeconds: 3, FailureThreshold: 36,
	}
}

func sidecarLivenessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/v1/healthz",
				Port: intstr.FromInt(agentd.AgentdAdminPort),
			},
		},
		// A wedged sidecar restarts the SIDECAR only — the workspace
		// container (opencode + supervisor) keeps running.
		InitialDelaySeconds: 15, PeriodSeconds: 10, TimeoutSeconds: 10, FailureThreshold: 8,
	}
}

func sidecarReadinessProbe(adminToken string) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/v1/readyz",
				Port: intstr.FromInt(agentd.AgentdAdminPort),
				// F1.4.2 parity with the main container's probes: readyz
				// is bearer-gated when the admin token is resolved (#933).
				// Without the header the probe 401s FOREVER — the sidecar
				// runs (startup/liveness use the open /v1/healthz) but the
				// pod never goes Ready. Found by the L3 kind run
				// (32421411899): sidecar gate readyz_first_200 fired at
				// +9s while kubelet's probe kept failing.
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
		InitialDelaySeconds: 2, PeriodSeconds: 5, TimeoutSeconds: 5, FailureThreshold: 12,
	}
}

// applyAgentdSidecar mutates the pod for sidecar mode: appends the
// native sidecar as the last init container and switches the main
// container to supervisor mode (entrypoint branch env + agentz HTTP
// liveness, #1632 fix #3). adminToken is buildPod's resolved admin-mux
// bearer (empty for legacy Secrets) — the sidecar's readiness probe and
// the main container's agentz liveness probe need it.
// No-op when disabled.
func (r *WorkspaceReconciler) applyAgentdSidecar(pod *corev1.Pod, workspace *v1.Workspace, adminToken string) {
	if !r.AgentdSidecarEnabled {
		return
	}

	pod.Spec.InitContainers = append(pod.Spec.InitContainers, r.buildAgentdSidecarContainer(workspace, adminToken))

	// US-4b: the two consumer-split volumes (Memory medium per the ruling —
	// the US-35.7 at-rest invariant is non-negotiable). agentd-config is
	// small (config + allowed-dirs + model-resolution warning);
	// agentd-secrets carries the reload cache, which holds full plaintext
	// batches — sized in the sandbox-cfg class.
	pod.Spec.Volumes = append(pod.Spec.Volumes,
		corev1.Volume{Name: agentdConfigVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: ptrQuantity("8Mi"),
		}}},
		corev1.Volume{Name: agentdSecretsVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: ptrQuantity("16Mi"),
		}}},
		corev1.Volume{Name: agentdTmpVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium:    corev1.StorageMediumMemory,
			SizeLimit: ptrQuantity("32Mi"),
		}}},
	)

	main := &pod.Spec.Containers[0]
	// US-70.1 R3 matrix finding: the base build wires the admin-mux
	// bearer into the main container for single-container mode (agentd
	// runs there). In sidecar mode this container is the uid-1000
	// supervisor + opencode, and design 0051 D1 keeps that bearer out of
	// uid-1000 space (the sidecar gets it via env instead) — strip it.
	// Design 0072 (review round 3): the bus env gets the SAME treatment,
	// both vars. The sidecar process consumes the bus (uid-2000 space);
	// the supervisor never reads it — but the supervisor seeds
	// opencode's spawn env from os.Environ() and every tool child could
	// printenv, and AGENTD_EVENTBUS_PASSWORD is the DEPLOYMENT-WIDE bus
	// Redis credential (cross-workspace reach, not a workspace secret).
	// The address strips alongside it: no function in uid-1000 space,
	// and internal topology is not workspace-visible by convention.
	main.Env = stripEnvVars(main.Env,
		"AGENTD_ADMIN_TOKEN", "AGENTD_ADMIN_TOKEN_FILE",
		"AGENTD_EVENTBUS_ADDR", "AGENTD_EVENTBUS_PASSWORD")
	// Step-2 migration: the main container runs the overlay supervisor
	// DIRECTLY — the baked entrypoint (runtime-image platform logic; the
	// 2026-08-25 stale-base supply chain) is bypassed. Its env work
	// moves here; the #863 verify moves into the supervisor itself
	// (supervise_selfverify.go, exit-81 contract preserved).
	//
	// S5 (pi-scoping §6): the subcommand follows spec.harness —
	// supervise-opencode (HTTP+SSE, one multi-session server) vs
	// supervise-pi (JSONL RPC, process-per-session). The harness-neutral
	// env (sidecar mode, restart marker) rides both branches; the
	// opencode branch stays byte-identical to the pre-S5 wiring (the
	// golden pod-spec diff pins it).
	main.Command = []string{agentdMountPath + agentdBinaryRelPath}
	main.Args = []string{harnessSupervisorSubcommand(workspace)}
	main.Env = append(main.Env,
		corev1.EnvVar{Name: "AGENTD_SIDECAR_MODE", Value: "1"},
		// The supervisor's crash-path and socket-restart markers land on
		// the same cross-uid-readable file the sidecar reads at boot.
		corev1.EnvVar{Name: "LLMSAFESPACES_RESTART_MARKER_PATH", Value: SidecarRestartMarkerEnv},
	)
	if workspaceHarness(workspace) == v1.HarnessPi {
		// pi: no opencode server exists — no OPENCODE_* env beyond the
		// password, no XDG auth.json discovery. The workspace password
		// still gates the harness-port HTTP bridge (the S4 transport's
		// basic auth); the main container receives it via env exactly
		// like the opencode branch — the delivery BOTH supervisors
		// share (readBridgePasswordEnv on the pi side). The supervisor
		// seeds it into its bridge and STRIPS it from the children's
		// inherited environment (pi_rpc.go — no passthrough leak).
		// The session-dir knob carries its in-process PVC-safe default
		// (/workspace/pi-sessions — S2); the AGENT dir is the shared
		// volume below (the sidecar renders it; both containers need
		// it RW).
		main.Env = append(main.Env,
			corev1.EnvVar{Name: "OPENCODE_SERVER_PASSWORD", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecretName(workspace.Name)},
					Key:                  "password",
				},
			}},
			corev1.EnvVar{Name: PiAgentDirEnvName, Value: piAgentDirMountPath},
			// The 0.44.47 models incident's fix (the #2331 follow-up):
			// the SAME render-target coordinate the sidecar gets. The
			// main container's uid-1000 supervisor is the LINK-OWNING
			// side of the farm — fs.protected_symlinks (a world-writable
			// sticky emptyDir denies every uid but the dir owner and
			// the LINK's owner from following a symlink) makes the
			// uid-2000 sidecar's links unreadable for the harness; the
			// supervisor's boot-time store-ensure creates the links as
			// its own uid BEFORE the first pi child spawns. The target
			// dir is 2770 (shared gid 1000): both uids render.
			corev1.EnvVar{Name: agentConfigTargetDirEnvName, Value: "/sandbox-runtime/agent-config/pi"},
			// The agent dir's bulky reproducible entries (pi's npm
			// package root) live on the PVC home: the supervisor links
			// /pi-agent/npm here at boot. The 32Mi memory-medium agent
			// dir could not hold the first-use package installs and hit
			// ENOSPC, silently truncating pi's own writes beside them
			// (tsk-gilded-harvest-notices). Credential-bearing files
			// (auth.json targets, mcp-auth.json) stay on tmpfs.
			corev1.EnvVar{Name: PiAgentStateDirEnvName, Value: piAgentStateDirPath},
		)
		// The shared pi agent dir: RW in the main container (the
		// supervise-pi children write their state beside the rendered
		// config), RW in the sidecar below (the ConfigWriter renders).
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name: piAgentDirVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumMemory,
				SizeLimit: ptrQuantity("32Mi"),
			}},
		})
		main.VolumeMounts = append(main.VolumeMounts, corev1.VolumeMount{
			Name: piAgentDirVolumeName, MountPath: piAgentDirMountPath,
		})
	} else {
		main.Env = append(main.Env,
			// US-4b: opencode reads agent-config.json from the RO
			// agentd-config mount.
			corev1.EnvVar{Name: "OPENCODE_CONFIG", Value: sidecarAgentConfigPath},
			// Entrypoint env work, relocated (entrypoint-opencode.sh): the
			// event system was an export; XDG home matches the sidecar's
			// auth.json discovery.
			corev1.EnvVar{Name: "XDG_DATA_HOME", Value: "/workspace/.local"},
			corev1.EnvVar{Name: "OPENCODE_EXPERIMENTAL_EVENT_SYSTEM", Value: "true"},
			// Was: `cat /sandbox-cfg/password` in bash — secretKeyRef is
			// fail-closed (missing Secret = container-create error, not a
			// silent gap).
			corev1.EnvVar{Name: "OPENCODE_SERVER_PASSWORD", ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: passwordSecretName(workspace.Name)},
					Key:                  "password",
				},
			}},
			// mise: PATH shims + MISE_DATA_DIR already come from the image
			// ENV — no `mise activate` needed for a non-shell PID 1. The
			// supervisor's buildEnvFrom sources secrets-env for the child.
		)
	}
	main.VolumeMounts = append(main.VolumeMounts, corev1.VolumeMount{
		Name: agentdConfigVolumeName, MountPath: agentdConfigMountPath, ReadOnly: true,
	})
	// Liveness in sidecar mode (#1632 fix #3): the sidecar-served
	// /v1/agentz on the shared-netns admin port. Pre-#1632 this was
	// tcpSocket on opencode's port — kernel-accept blind to a
	// wedged-but-listening event loop (the 2026-10-08 incident: three
	// wedge episodes, zero restarts). agentz fails only on a SUSTAINED
	// unhealthy episode (10m default, health-cache episode clock —
	// brief recoveries do not reset it), so the #892 starved-healthy
	// burst profile never trips it. Blast radius: kubelet restarts the
	// WORKSPACE container (opencode+supervisor); the sidecar cannot
	// cascade an opencode kill — its own process-only healthz liveness
	// restarts the SIDECAR at 80s and a restarted sidecar's cache is
	// uninitialized (agentz healthy), so the sustain window restarts.
	// The old "backwards restart" objection (sidecar wedge restarting
	// opencode) is dissolved by that asymmetry.
	main.LivenessProbe = &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/v1/agentz",
				Port: intstr.FromInt(agentd.AgentdAdminPort),
				// Bearer-gated like readyz (F1.4.2); the probe header
				// carries the same admin token the readyz probe does.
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
		// Sustain (10m) + kubelet margin: failureThreshold 12 × 10s = 120s
		// — deliberately ABOVE the sidecar's own liveness-restart horizon
		// (8×10s = 80s): a hung sidecar mux can refuse agentz for up to
		// ~80s before the SIDECAR's own probe recovers it; sizing this
		// threshold above that prevents the same window from also draining
		// the main container's budget (worst case there is ONE bounded dual
		// restart, not a loop — a recovered sidecar serves 200 and both
		// streaks reset). Total wedge→restart ≈ 10m + 120s.
		InitialDelaySeconds: 15, PeriodSeconds: 10, TimeoutSeconds: 10, FailureThreshold: 12,
	}

	// US-4b: the credential-setup init writes the bootstrap pair and the
	// materialize base into the relocated stores (RW here; the sidecar
	// takes over as the writer once serving). AGENTD_SIDECAR_MODE drives
	// the script's guarded relocation branch (chmod 0770 rt dirs +
	// relocated bootstrap --out flags).
	if cred := initContainerByName(pod, credentialSetupContainerName); cred != nil {
		cred.Env = append(cred.Env,
			corev1.EnvVar{Name: "AGENTD_SIDECAR_MODE", Value: "1"},
			corev1.EnvVar{Name: "LLMSAFESPACES_AGENT_CONFIG_PATH", Value: sidecarAgentConfigPath},
			corev1.EnvVar{Name: "LLMSAFESPACES_SECRETS_ENV_PATH", Value: sidecarSecretsEnvPath},
			// The boot files this init writes (secrets-env, reload cache)
			// are READ by the uid-2000 sidecar across the split — they
			// must materialize 0640 (rt/* files follow the reload state's
			// modes for consistency).
			corev1.EnvVar{Name: "LLMSAFESPACES_CROSS_UID_FILES", Value: "1"},
		)
		cred.VolumeMounts = append(cred.VolumeMounts,
			corev1.VolumeMount{Name: agentdConfigVolumeName, MountPath: agentdConfigMountPath},
			corev1.VolumeMount{Name: agentdSecretsVolumeName, MountPath: agentdSecretsMountPath},
		)
	}
}

// initContainerByName returns a mutable pointer to the named init
// container, or nil when absent.
func initContainerByName(pod *corev1.Pod, name string) *corev1.Container {
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == name {
			return &pod.Spec.InitContainers[i]
		}
	}
	return nil
}

// stripEnvVars removes the named variables from an env list, returning
// the filtered copy (used by applyAgentdSidecar to keep single-container
// credential wiring out of the uid-1000 supervisor's env).
func stripEnvVars(env []corev1.EnvVar, names ...string) []corev1.EnvVar {
	drop := make(map[string]struct{}, len(names))
	for _, n := range names {
		drop[n] = struct{}{}
	}
	out := make([]corev1.EnvVar, 0, len(env))
	for _, e := range env {
		if _, banned := drop[e.Name]; banned {
			continue
		}
		out = append(out, e)
	}
	return out
}
