package workspace

import (
	"context"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type WorkspaceReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// APIReader is the manager's DIRECT (non-cached) reader for
	// cluster-scoped lookups on the reconcile path (#1587): RuntimeEnvironment
	// resolution (pod_builder.go) and StorageClass WFFC detection (pvc.go).
	// A cached Get of these unwatched cluster-scoped types lazily starts an
	// informer that blocks forever when RBAC withholds the list/watch (#1551)
	// — wedging workers silently; direct reads fail fast and requeue.
	// Wired to mgr.GetAPIReader() in SetupControllers; SetupWithManager
	// refuses nil. DirectReader() serves lookups; never use r.Client for them.
	APIReader client.Reader

	// HostResolver is used by the per-workspace NetworkPolicy generator
	// (network_policy.go) to resolve declared FQDNs to /32 ipBlocks at
	// reconcile time. Tests inject a stub; production uses
	// defaultHostResolver (net.DefaultResolver) when nil.
	HostResolver HostResolver

	// SandboxNetwork is the workspace network sandbox config
	// (sandbox_network.go): the pre-create policy gate and the workspace
	// DNS resolver. Zero value = both off.
	SandboxNetwork SandboxNetworkConfig

	// InferenceRelayURL is the self-hosted relay URL for free-tier inference
	// (Epic 42 InferenceRelay fleet). When set, workspace pods route opencode
	// free-tier provider requests through this URL for IP distribution. When
	// empty (the chart default), opencode uses its default gateway
	// (opencode.ai/zen/v1) directly with the built-in `public` key.
	InferenceRelayURL string

	// OrgStatusClient, when non-nil AND the workspace belongs to an org
	// (Spec.Owner.OrgID != ""), is consulted on every Active reconcile to drive
	// D20 org-level suspension: if the org is suspended, the workspace
	// transitions Active → Suspending (pod killed, PVC retained). The client is
	// nil when --api-service-url is unset, disabling the feature. Lookups are
	// cached (30s TTL); a lookup failure fails open (workspace keeps running).
	OrgStatusClient OrgStatusClient

	// BoardPendingClient, when non-nil, is consulted by the AUTOMATIC
	// idle-suspend before it fires (tsk-fuzzy-whistle-recants; 2026-12-15
	// b7e9c337): pending board work (pkg/board/pending_counts.go) defers
	// the suspend, bounded by IdleSuspendMaxDeferral, and the deferral is
	// loud (log + IdleSuspendDeferred condition + event, carrying the
	// counts).
	// The explicit owner suspend (Spec.Suspend) is honored BEFORE this
	// consult — the veto guards the automatic path only. The client is nil
	// when --api-service-url is unset (inert seam: pre-fix semantics). A
	// lookup failure fails toward DEFER (do not suspend) — a suspension
	// with pending work burns claims; a kept-alive idle pod costs one
	// reconcile cycle.
	BoardPendingClient BoardPendingClient

	// IdleSuspendMaxDeferral bounds how long the automatic idle-suspend
	// may stay deferred (busy session, pending board work, or an
	// unavailable board answer) once the idle timeout has passed
	// (settings audit S3 / F5). The deferral start is the
	// IdleSuspendDeferred condition's LastTransitionTime. 0 =
	// defaultIdleSuspendMaxDeferral (--idle-suspend-max-deferral).
	IdleSuspendMaxDeferral time.Duration

	// WorkspaceTerminationGraceSeconds (#1507) bounds every workspace
	// pod's graceful termination: on pod deletion kubelet SIGTERMs
	// agentd, whose serial shutdown budget (HTTP drain 25s → bg wait 5s
	// → opencode child SIGTERM→SIGKILL 5s) fits inside the default 40s.
	// The SUSPEND path deliberately does NOT wait for busy sessions
	// (#1507): this grace IS the bounded graceful opencode termination;
	// the hard cut at expiry is the deadline. 0 = controller default
	// (40s, the serial budget + margin). Sourced from
	// --workspace-termination-grace-seconds / Helm
	// controller.workspaceTerminationGraceSeconds.
	WorkspaceTerminationGraceSeconds int64

	// ExplicitLimitsReady reports whether the one-time legacy-limits
	// migration (limits_backfill.go) has completed. While it returns
	// false, the Creating phase backfills the legacy limit into any CR
	// still lacking spec.resources.{cpuLimit,memoryLimit} before building
	// its pod, so no pre-existing workspace is ever rebuilt at
	// limit == request. Nil = no migration wired (no inline backfill).
	ExplicitLimitsReady func() bool
	// LegacyLimitsCaps clamps the inline backfill exactly like the
	// migration runnable (the webhook caps).
	LegacyLimitsCaps ResourceCaps

	// DefaultRuntimeClass is the container runtime class applied to all
	// workspace pods (Epic 51 S51.1). Typically "gvisor" for production
	// multi-tenant deployments to provide kernel-level isolation against
	// container escape. Empty means use the default (runc). Set via
	// --default-runtime-class controller flag, sourced from Helm
	// .Values.gvisor.defaultRuntimeClass (only set when .Values.gvisor.enabled
	// is true). Individual workspaces can override via spec.runtimeClass for
	// compatibility opt-out (admin-gated).
	DefaultRuntimeClass string

	// APIServiceURL is the in-cluster URL of the API service, used by the
	// workspace init container's bootstrap subcommand (Epic 35 US-35.4) to
	// fetch decrypted credentials via POST /internal/v1/pod-bootstrap. Same
	// value as --api-service-url (also used for OrgStatusClient). When empty,
	// the bootstrap subcommand degrades gracefully (empty secrets, pod boots
	// without credentials; the notify-pull path handles delivery).
	APIServiceURL string

	// PreviewOriginBaseDomain (Epic 66 Phase 1): when non-empty, workspace
	// pods receive PREVIEW_ORIGIN_BASE_DOMAIN so agentd's dev_preview_url
	// MCP tool emits the per-workspace-origin bootstrap URL instead of the
	// path-based URL. Sourced from the same previewOrigin.baseDomain chart
	// value the API consumes — one flag enables the deployment-wide mode.
	// Empty = path-based dev preview (unchanged behavior).
	PreviewOriginBaseDomain string

	// BedrockRegion (bedrock-irsa-design-sketch.md §1/§2): when non-empty,
	// workspace pods receive AWS_REGION set to this value. Neither the EKS
	// Pod Identity webhook nor opencode's/pi's native Bedrock providers set
	// a region on their own — the webhook injects only AWS_ROLE_ARN and
	// AWS_WEB_IDENTITY_TOKEN_FILE (confirmed: AWS's own IRSA webhook docs),
	// and both harnesses' Bedrock credential-resolution paths read
	// AWS_REGION/AWS_DEFAULT_REGION from the process environment with no
	// config-file equivalent in either harness's schema. This is therefore
	// a plain pod-level env var, not routed through either harness's
	// config/auth files, matching the CDK repo's BEDROCK_INVOKE_MODEL_ARNS
	// region (must stay in lockstep with it — see BEDROCK_REGION in the
	// cluster-config ConfigMap this value is sourced from). Empty = no
	// AWS_REGION set (Bedrock unusable without one; harness default of
	// us-east-1 would silently target the wrong region's inference
	// profiles otherwise).
	BedrockRegion string

	// BedrockInvokeRoleArn (bedrock-irsa-design-sketch.md §1/§7): the IAM
	// role ARN ensureWorkspaceServiceAccount annotates every per-workspace
	// ServiceAccount with (eks.amazonaws.com/role-arn), so each workspace
	// pod's IRSA identity can assume it. Sourced from the CDK repo's
	// BedrockInvokeRole output (BEDROCK_INVOKE_ROLE_ARN in the
	// cluster-config ConfigMap), consumed here via a new chart value
	// rather than the external-secrets-operator pattern (a single static
	// ServiceAccount) because Bedrock's trust condition is the wildcard
	// system:serviceaccount:llmsafespaces:workspace-* — every per-workspace
	// SA this controller creates needs the SAME annotation, and this
	// controller — not the Helm chart — is what creates those SAs. Empty
	// = no annotation added (today's behavior; a workspace SA with no
	// Bedrock annotation simply cannot assume the role, which is a safe
	// default for installs that haven't deployed the CDK role yet).
	BedrockInvokeRoleArn string

	// EventbusAddr (design 0072, the workspace bus rollout): when
	// non-empty, every agentd sidecar receives AGENTD_EVENTBUS_ADDR with
	// this value — a plaintext host:port or redis:// URL WITHOUT
	// credentials (the pod spec is no place for a password) — and the
	// bus goes live for that workspace (the notifier's delivery leg
	// rides the stream with the v1 point-to-point fallback). Empty (the
	// default) = the bus stays dormant in every pod, exactly the
	// pre-0072 posture. Same value as --workspace-eventbus-addr.
	EventbusAddr string

	// BoardPresenceV2Disabled (S8, settings audit F23 / 05 §4 X9): the
	// agentd half of the board.presenceV2 kill-switch. When true, every
	// workspace pod's agentd process gets LLMSAFESPACES_BOARD_PRESENCEV2=
	// false (agentd's boardTransportV2Enabled reads it; unset = ON). False
	// (the zero value and the default) injects nothing — pod specs stay
	// byte-identical to the pre-S8 default. Same value as
	// !--board-presence-v2.
	BoardPresenceV2Disabled bool

	// ProviderDeadlines (#2585): the provider first-token / stall /
	// request-total bounds injected into every workspace pod's agentd
	// (provider_deadlines.go). The zero value injects nothing (agentd's
	// shipped defaults apply), so default pod specs are unchanged.
	ProviderDeadlines ProviderDeadlineConfig

	// EventbusPasswordSecretName/Key carry the bus Redis credentials to
	// the sidecar as a secretKeyRef (AGENTD_EVENTBUS_PASSWORD) — the
	// platform credentials secret the API itself uses is the natural
	// source (e.g. llmsafespaces-credentials/redis-password). Boot
	// validation checks the NAME:KEY SYNTAX only — the secret's
	// existence in the cluster is NOT looked up at startup, so a
	// typo'd name boots clean and surfaces per-pod as a
	// CreateContainerConfigError at pod create (visible, not silent:
	// the workspace never goes Ready with a broken reference).
	EventbusPasswordSecretName string
	EventbusPasswordSecretKey  string

	// APIPublicURL (#1332) is the externally reachable API origin wired
	// into every container that runs agentd tooling as
	// LLMSAFESPACE_API_PUBLIC_URL — the origin the dev_preview_url MCP
	// tool bakes into user-facing URLs. Distinct from APIServiceURL
	// (in-cluster, load-bearing for bootstrap): in sidecar mode the tool
	// runs in the sidecar, whose LLMSAFESPACE_API_URL is deliberately the
	// svc coordinate. When unset and PreviewOriginBaseDomain is set, the
	// controller derives https://api.<baseDomain>; when both are unset
	// the env is omitted and the tool validates LLMSAFESPACE_API_URL,
	// refusing cluster-internal values. Same value as --api-public-url
	// (Helm value controller.apiPublicURL).
	APIPublicURL string
	// #863 agentd overlay delivery. When AgentdImage is set, buildPod pins a
	// digest-addressed image volume into every workspace pod and the
	// supervisor self-verifies the binary's sha256 against the per-arch
	// pins before exec (design 0053 — the deleted entrypoint's check
	// moved into the binary). All three fields must be set together (validated at
	// startup by validateAgentdDeliveryConfig). Empty AgentdImage = legacy
	// mode (binary baked into runtimes/base; no volume, mount, or env).
	AgentdImage             string
	AgentdBinarySHA256AMD64 string
	AgentdBinarySHA256ARM64 string

	// AgentdUpdatePolicyDefault is the INSTANCE-level default for
	// #1746 agentdDelivery.updatePolicy (--agentd-update-policy; Helm
	// controller.agentdDelivery.updatePolicy). Empty = OnRefresh, the
	// product posture (running pods are never rolled on a digest bump;
	// the desired digest applies at the next natural pod recreation).
	// A per-workspace spec.agentdDelivery.updatePolicy overrides this.
	AgentdUpdatePolicyDefault v1.AgentdUpdatePolicy

	// FleetVersion (RC-A, 2026-10-30 incident) is the platform release
	// THIS controller was deployed with — the chart appVersion, stamped
	// into the binary by the same release pipeline that stamps every
	// workspace agentd (wired from pkg/version.Version at Setup time;
	// injectable in tests). The health poll compares each workspace
	// agentd's self-reported healthz version against it
	// (agentd_version_visibility.go): older ⇒ AgentdVersionStale
	// condition + event + gauge. Empty/"unknown" (an unstamped dev
	// build) disables the comparison — incomparable is reported, not
	// guessed.
	FleetVersion string

	// Design 0053 §4.2 opencode overlay delivery. When OpencodeImage is
	// set, buildPod pins a digest-addressed image volume into every
	// workspace pod (RO mount at /opencode on the workspace container
	// only) and the supervisor verifies the binary's sha256 against the
	// per-arch pins before spawn. All three fields must be set together
	// (validated at startup by validateOpencodeDeliveryConfig). Empty
	// OpencodeImage = baked-in mode (opencode stays in runtimes/base; S1
	// default — the feature is opt-in and inert until the base strip).
	OpencodeImage             string
	OpencodeBinarySHA256AMD64 string
	OpencodeBinarySHA256ARM64 string

	// Second-harness pi overlay delivery (design 0053 §5.4, scoping
	// report §2.3): when PiImage is set, buildPod pins a digest-addressed
	// image volume into every workspace pod (RO mount at /pi on the
	// workspace container only) and the supervisor verifies the pi
	// binary's sha256 against the per-arch pins before any harness spawn.
	// There is no baked fallback — validatePiDeliveryConfig refuses an
	// empty image at startup (pi never shipped in runtimes/base).
	PiImage             string
	PiBinarySHA256AMD64 string
	PiBinarySHA256ARM64 string

	// Legacy harness-backfill skew bookkeeping (owner report
	// 2026-11-16 — refresh-compute dead on .15): harnessBackfillAttemptAt
	// records the LAST STAMP ATTEMPT per workspace (namespace/name) whose
	// spec.harness=opencode write did not PERSIST — the pre-.15-CRD skew
	// shape (helm never upgrades crds/; a structural apiserver silently
	// prunes the unknown field and returns success). One attempt per
	// harnessBackfillRetryInterval per workspace: no hot write loop
	// against a pruning apiserver, and the phase machine keeps running
	// while the stamp waits out the window (see harness_binding.go).
	// Guarded by harnessBackfillMu (maxConcurrentReconciles > 1).
	harnessBackfillMu        sync.Mutex
	harnessBackfillAttemptAt map[string]time.Time

	// CRD-skew capability probe bookkeeping (issue #2092, observability
	// arm): harnessCRDProbeAt records the last probe AT for the one
	// (crd, field) series this controller verdicts on — the on-skew
	// re-probe cadence (reprobeHarnessCRDAfterHealWindow) so the gauge
	// heals within minutes of the operator applying the CRD even when
	// no legacy workspace backfills over it. Piggybacked on reconciles
	// (no standalone loop); guarded by harnessCRDProbeMu.
	harnessCRDProbeMu       sync.Mutex
	harnessCRDProbeAt       map[string]time.Time
	harnessCRDStartupProbed bool

	// AgentdSidecarEnabled (design 0051 US-2, chart-gated, default
	// false): when true, buildPod appends the native agentd sidecar and
	// switches the main container to supervise-opencode mode. Requires
	// AgentdImage (validated at startup) — the sidecar runs the same
	// digest-pinned delivery artifact.
	AgentdSidecarEnabled bool
	// UploadStaging (design 0060 PR 2.5): the env knobs landed on BOTH
	// agentd-bearing containers. Zero value = no env = agentd defaults.
	UploadStaging UploadStagingConfig

	// Recorder emits Kubernetes events on the Workspace (agentd verify
	// failures). Injected from mgr.GetEventRecorderFor() in production;
	// a FakeRecorder in tests.
	Recorder record.EventRecorder

	// lastDeepStatus tracks the last time enrichAgentStatus was called per
	// workspace. In-memory only — lost on controller restart (acceptable;
	// the next reconcile will just call it immediately).
	lastDeepStatus   map[string]time.Time
	lastDeepStatusMu sync.Mutex

	// drainStates tracks the per-workspace pre-deletion drain window (#761):
	// when a deferrable pod deletion (suspend, restart-generation bump,
	// architecture drift, password-secret heal) last observed busy sessions
	// and last observed progress. In-memory only — lost on controller
	// restart, which restarts the drain window (documented in
	// session_drain.go).
	drainStates   map[string]*podDrainState
	drainStatesMu sync.Mutex

	// MaxConcurrentReconciles: how many DIFFERENT workspaces reconcile in
	// parallel (controller-runtime never runs the same object concurrently,
	// so per-workspace state stays single-writer). 0/negative = framework
	// default (1 = fully serial). The default serial behavior made fleet
	// resume linear (~8s per workspace — 40 workspaces ≈ 5+ minutes, run
	// 33811397260); main.go clamps this to 1..64 to bound apiserver load.
	MaxConcurrentReconciles int

	// RelayStaging (Epic 72 / design 0058, US-72.3): when non-nil, every
	// Creating/Active reconcile runs the staging pass — seal bound BYO
	// llm-provider credentials into llm-relay envelope Secrets, mint scoped
	// tokens, write the workspace-namespace handoff Secret, maintain the
	// CredentialsStaged/CredentialStale/CredentialRejected conditions, and
	// run the §4.2 DR/residual-window terminator. NIL (the default —
	// --relay-only-key-delivery=false) means zero behavior change: the
	// legacy raw-key path and byte-identical batches.
	RelayStaging *RelayStagingConfig
}

func (r *WorkspaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	start := time.Now()
	logger := log.FromContext(ctx).WithValues("workspace", req.NamespacedName)

	workspace := &v1.Workspace{}
	if err := r.Get(ctx, req.NamespacedName, workspace); err != nil {
		if errors.IsNotFound(err) {
			observeReconcileDuration("Workspace", "ok", time.Since(start))
			return ctrl.Result{}, nil
		}
		countReconcileError("Workspace", "get_failed")
		observeReconcileDuration("Workspace", "error", time.Since(start))
		return ctrl.Result{}, err
	}

	var result ctrl.Result
	var err error

	if !workspace.DeletionTimestamp.IsZero() {
		result, err = r.handleDeletion(ctx, workspace)
	} else {
		// #2092 CRD-skew observability: the once-per-process capability
		// probe settles the llmsafespaces_crd_skew gauge before any
		// pruned write is observed (see crd_skew.go — riding the first
		// reconcile means the probe's namespace is one this controller
		// holds create RBAC for by construction).
		r.probeHarnessCRDCapabilityOnce(ctx, workspace.Namespace)
		// Harness bind-once invariant (owner ruling 2026-11-16),
		// before phase dispatch so every phase observes it: legacy
		// marker-less empty-harness workspaces are backfilled to
		// explicit opencode (handled = stop this pass; the requeue
		// re-reads the bound object); born-unbound workspaces fall
		// through — their no-pod gate lives in handleCreating.
		if handled, hRes, hErr := r.reconcileHarnessBinding(ctx, workspace); handled {
			if hErr != nil {
				countReconcileError("Workspace", "phase_handler")
				observeReconcileDuration("Workspace", "error", time.Since(start))
			} else {
				observeReconcileDuration("Workspace", "ok", time.Since(start))
			}
			return hRes, hErr
		}
		switch workspace.Status.Phase {
		case "", v1.WorkspacePhasePending:
			result, err = r.handlePending(ctx, workspace)
		case v1.WorkspacePhaseCreating:
			result, err = r.handleCreating(ctx, workspace)
		case v1.WorkspacePhaseActive:
			result, err = r.handleActive(ctx, workspace)
		case v1.WorkspacePhaseSuspending:
			result, err = r.handleSuspending(ctx, workspace)
		case v1.WorkspacePhaseSuspended:
			result, err = r.handleSuspended(ctx, workspace)
		case v1.WorkspacePhaseResuming:
			result, err = r.handleResuming(ctx, workspace)
		case v1.WorkspacePhaseTerminating:
			result, err = r.handleTerminating(ctx, workspace)
		case v1.WorkspacePhaseFailed:
			result, err = r.handleFailed(ctx, workspace)
		default:
			logger.Info("Unknown workspace phase", "phase", workspace.Status.Phase)
			observeReconcileDuration("Workspace", "ok", time.Since(start))
			return ctrl.Result{}, nil
		}
	}

	if err != nil {
		countReconcileError("Workspace", "phase_handler")
		observeReconcileDuration("Workspace", "error", time.Since(start))
	} else {
		observeReconcileDuration("Workspace", "ok", time.Since(start))
	}
	return result, err
}

func (r *WorkspaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		return errClusterReaderUnwired
	}
	bld := ctrl.NewControllerManagedBy(mgr).
		For(&v1.Workspace{}).
		Owns(&corev1.Pod{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		// Owning the workspace's PVC means the reconciler is woken
		// immediately on PVC events (Bound, Lost, Pending → Bound).
		// Without this, the Pending phase relies on the reconcile-loop
		// poll interval (requeueCreating) to notice the PVC has bound,
		// adding up to ~5s of dead time on every cold start. With it,
		// the Bound transition triggers a reconcile within milliseconds.
		// Workspace owns its PVC via SetControllerReference at PVC
		// creation in handlePending, so the watch is exact (no
		// cross-workspace fan-out).
		Owns(&corev1.PersistentVolumeClaim{})
	if r.MaxConcurrentReconciles > 0 {
		bld = bld.WithOptions(controller.Options{MaxConcurrentReconciles: r.MaxConcurrentReconciles})
	}
	return bld.Complete(r)
}

// sanitizeLabelValue maps a runtime image reference to a valid k8s
// label value. K8s label values must match
// `(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])?` (max 63 chars, no
// `/`, `:`, `@`, etc.).
//
// Pre-fix this only replaced `:`. After image-pull-style runtimes
// became common (workspaces with `Spec.Runtime: ghcr.io/.../base:latest`
// — which the G2 webhook now requires), the slashes still in the
// value caused pod-creation kube-apiserver rejection:
//
//	metadata.labels: Invalid value: "ghcr.io/.../base_latest"
//
// We now also replace `/` and `@`, then truncate to 63 chars (k8s
// label-value max) preserving leading + trailing alphanumerics.
func sanitizeLabelValue(s string) string {
	r := strings.NewReplacer(":", "_", "/", "_", "@", "_")
	out := r.Replace(s)
	if len(out) > 63 {
		out = out[len(out)-63:]
	}
	for len(out) > 0 && !isLabelChar(out[0]) {
		out = out[1:]
	}
	for len(out) > 0 && !isLabelChar(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	if out == "" {
		out = "unspecified"
	}
	return out
}

func isLabelChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// imageTagFromPod extracts the human-readable image tag for the first
// container of a running pod. It prefers the resolved ImageID from
// ContainerStatuses over the requested image in Spec, because the spec
// carries the tag at scheduling time (which may be stale during a rolling
// upgrade), while ImageID reflects what was actually pulled.
//
// ImageID format varies by container runtime:
//
//	docker tag+digest  : "ghcr.io/org/img:ts-123@sha256:<hex>"  → "ts-123"
//	docker tag only    : "ghcr.io/org/img:ts-123"               → "ts-123"
//	containerd digest  : "ghcr.io/org/img@sha256:<hex>"         → no tag; fallback to spec
//	bare digest        : "sha256:<hex>"                         → no tag; fallback to spec
//	empty ImageID      : ""                                     → fallback to spec
//
// In all cases where a tag cannot be determined from ImageID the function
// falls back to parsing Spec.Containers[0].Image, which is always present
// for a schedulable pod.
func imageTagFromPod(pod *corev1.Pod) string {
	if pod == nil || len(pod.Spec.Containers) == 0 {
		return ""
	}

	// Attempt to extract tag from the resolved ImageID.
	if len(pod.Status.ContainerStatuses) > 0 {
		if tag := tagFromImageID(pod.Status.ContainerStatuses[0].ImageID); tag != "" {
			return tag
		}
	}

	// Fallback: parse the spec image (requested tag, not necessarily pulled tag).
	return tagFromSpecImage(pod.Spec.Containers[0].Image)
}

// tagFromImageID extracts the tag portion from a container runtime ImageID.
// Returns "" if the ImageID carries no tag (digest-only or empty).
func tagFromImageID(imageID string) string {
	if imageID == "" {
		return ""
	}
	// Strip digest suffix (everything from "@" onward) so that
	// "ghcr.io/org/img:ts-123@sha256:abc" becomes "ghcr.io/org/img:ts-123".
	// Using "@" rather than "@sha256:" handles any digest algorithm (sha512,
	// etc.) even though sha256 is the only algorithm used by current runtimes.
	ref := imageID
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	// If nothing remains after digest strip, or the result is itself a bare
	// digest (containerd records "sha256:<hex>" with no registry prefix),
	// there is no tag.
	if ref == "" || strings.Contains(ref, ":") && !strings.Contains(ref, "/") {
		// bare digest: looks like "sha256:abc" — colon present but no slash
		return ""
	}
	// Extract tag after the last colon, but only if the colon is not part of
	// a port number in a registry host (e.g. "registry.local:5000/img" has no
	// tag). A tag colon must appear after the last "/" in the path.
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[lastColon+1:]
	}
	return ""
}

// tagFromSpecImage extracts the tag from a spec image reference, returning
// the full reference if no tag separator is found (untagged image).
func tagFromSpecImage(image string) string {
	if image == "" {
		return ""
	}
	lastSlash := strings.LastIndex(image, "/")
	lastColon := strings.LastIndex(image, ":")
	if lastColon > lastSlash {
		return image[lastColon+1:]
	}
	return image
}

// publicAPIURL resolves the origin wired as LLMSAFESPACE_API_PUBLIC_URL
// (#1332): the explicit flag, else the https://api.<baseDomain> derivation
// when only preview origins are configured, else empty (env omitted — the
// agentd tool then validates LLMSAFESPACE_API_URL and refuses
// cluster-internal values). Single derivation point; both pod builders
// consume it.
func (r *WorkspaceReconciler) publicAPIURL() string {
	if r.APIPublicURL != "" {
		return r.APIPublicURL
	}
	if r.PreviewOriginBaseDomain != "" {
		return "https://api." + r.PreviewOriginBaseDomain
	}
	return ""
}

// --- Operations Metrics ---

var workspacePhaseTransitions = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "llmsafespaces_workspace_phase_transitions_total",
	Help: "Workspace phase transitions observed by the controller.",
}, []string{"from_phase", "to_phase"})
